package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ExternalEngine manages an external sing-box binary subprocess.
type ExternalEngine struct {
	mu          sync.Mutex
	binPath     string
	workDir     string
	logCB       LogCallback
	cmd         *exec.Cmd
	cancel      context.CancelFunc
	done        chan struct{}
	running     bool
	configFile  string
	tempConfig  bool
	clashAddr   string
	clashSecret string
	version     string
}

// NewExternalEngine creates an engine backed by an external sing-box executable.
// If binPath is empty, "sing-box" is looked up on PATH.
func NewExternalEngine(binPath, workDir string, logCB LogCallback) *ExternalEngine {
	bin := strings.TrimSpace(binPath)
	if bin == "" {
		bin = "sing-box"
	}
	return &ExternalEngine{
		binPath: bin,
		workDir: strings.TrimSpace(workDir),
		logCB:   logCB,
	}
}

func (e *ExternalEngine) Mode() string { return "external" }

func (e *ExternalEngine) Version() string {
	e.mu.Lock()
	cached := e.version
	bin := e.binPath
	e.mu.Unlock()
	if cached != "" {
		return cached
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, bin, "version").CombinedOutput()
	if err != nil {
		return "external"
	}
	ver := parseSingboxVersionOutput(string(out))
	if ver == "" {
		ver = "external"
	}
	e.mu.Lock()
	e.version = ver
	e.mu.Unlock()
	return ver
}

func (e *ExternalEngine) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

func (e *ExternalEngine) ClashAPIAddr() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clashAddr
}

func (e *ExternalEngine) ClashAPISecret() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clashSecret
}

// Validate writes configJSON to a temporary file and runs `sing-box check -c <temp>`.
func (e *ExternalEngine) Validate(configJSON []byte) error {
	if len(configJSON) == 0 {
		return errors.New("empty sing-box config")
	}

	e.mu.Lock()
	bin := e.binPath
	workDir := e.workDir
	e.mu.Unlock()

	tmpDir := workDir
	if tmpDir != "" {
		if err := os.MkdirAll(tmpDir, 0o755); err != nil {
			tmpDir = ""
		}
	}
	tmpFile, err := os.CreateTemp(tmpDir, "sub2proxy-check-*.json")
	if err != nil {
		return fmt.Errorf("create temp validation config: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	if _, err := tmpFile.Write(configJSON); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("write temp validation config: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp validation config: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, bin, "check", "-c", tmpPath).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return errors.New(RedactConfigError(msg, configJSON))
	}
	return nil
}

// Start writes configJSON to disk and spawns `sing-box run -c <file>`.
func (e *ExternalEngine) Start(ctx context.Context, configJSON []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.running {
		return errors.New("external core is already running")
	}
	return e.startLocked(ctx, configJSON)
}

// Reload validates configJSON first, then restarts the external sing-box process.
func (e *ExternalEngine) Reload(ctx context.Context, configJSON []byte) error {
	if err := e.Validate(configJSON); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if err := e.stopLocked(); err != nil {
		return fmt.Errorf("stop previous external core: %w", err)
	}
	return e.startLocked(ctx, configJSON)
}

// Stop terminates the running external sing-box process cleanly.
func (e *ExternalEngine) Stop() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopLocked()
}

func (e *ExternalEngine) startLocked(ctx context.Context, configJSON []byte) error {
	if len(configJSON) == 0 {
		return errors.New("empty sing-box config")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	preparedJSON, clashAddr, clashSecret, err := ensureExternalClashAPI(configJSON)
	if err != nil {
		return err
	}

	configPath, isTemp, err := e.writeConfigFileLocked(preparedJSON)
	if err != nil {
		return err
	}

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, e.binPath, "run", "-c", configPath)
	if e.workDir != "" {
		cmd.Dir = e.workDir
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		if isTemp {
			_ = os.Remove(configPath)
		}
		return fmt.Errorf("attach stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		if isTemp {
			_ = os.Remove(configPath)
		}
		return fmt.Errorf("attach stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		cancel()
		if isTemp {
			_ = os.Remove(configPath)
		}
		return fmt.Errorf("start external sing-box (%s): %w", e.binPath, err)
	}

	var recentMu sync.Mutex
	var recentLines []string
	captureLine := func(line string) {
		recentMu.Lock()
		if len(recentLines) < 20 {
			recentLines = append(recentLines, line)
		}
		recentMu.Unlock()
	}

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	logCB := e.logCB
	go func() {
		defer pipeWG.Done()
		streamProcessLogs(stdoutPipe, clashSecret, logCB, captureLine)
	}()
	go func() {
		defer pipeWG.Done()
		streamProcessLogs(stderrPipe, clashSecret, logCB, captureLine)
	}()

	done := make(chan struct{})
	e.cmd = cmd
	e.cancel = cancel
	e.done = done
	e.configFile = configPath
	e.tempConfig = isTemp
	e.clashAddr = clashAddr
	e.clashSecret = clashSecret

	var waitErr error
	go func() {
		pipeWG.Wait()
		waitErr = cmd.Wait()
		close(done)
		e.mu.Lock()
		if e.cmd == cmd {
			e.running = false
		}
		e.mu.Unlock()
	}()

	exitError := func() error {
		recentMu.Lock()
		errOutput := strings.Join(recentLines, "\n")
		recentMu.Unlock()
		if errOutput != "" {
			return fmt.Errorf("external sing-box exited before readiness: %s", RedactConfigError(errOutput, preparedJSON))
		}
		if waitErr != nil {
			return fmt.Errorf("external sing-box exited before readiness: %w", waitErr)
		}
		return errors.New("external sing-box exited before readiness")
	}

	// Wait for the authenticated controller instead of assuming that a
	// spawned process has finished binding its listeners.
	startCtx, stopWaiting := context.WithTimeout(ctx, 10*time.Second)
	defer stopWaiting()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	client := NewClashClient(clashAddr, clashSecret)
	for err == nil {
		select {
		case <-done:
			err = exitError()
		case <-startCtx.Done():
			err = fmt.Errorf("wait for external sing-box readiness: %w", startCtx.Err())
		case <-ticker.C:
			checkCtx, cancel := context.WithTimeout(startCtx, 250*time.Millisecond)
			version, checkErr := client.Version(checkCtx)
			cancel()
			if checkErr == nil && version != "" && startCtx.Err() == nil {
				select {
				case <-done:
					err = exitError()
				default:
					e.running = true
					return nil
				}
			}
		}
	}
	return errors.Join(err, e.stopLocked())
}

func (e *ExternalEngine) stopLocked() error {
	if e.cmd == nil || e.done == nil {
		e.running = false
		e.clashAddr = ""
		e.clashSecret = ""
		return nil
	}

	cmd := e.cmd
	done := e.done
	cancel := e.cancel
	cfgPath := e.configFile
	isTemp := e.tempConfig

	// Attempt graceful shutdown on Unix, kill on Windows or if grace period expires.
	if cmd.Process != nil {
		if runtime.GOOS != "windows" {
			_ = cmd.Process.Signal(os.Interrupt)
		} else {
			_ = cmd.Process.Kill()
		}
	}

	// The monitor closes done before acquiring mu to update the engine state.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		if cancel != nil {
			cancel()
		}
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	if cancel != nil {
		cancel()
	}
	if isTemp && cfgPath != "" {
		_ = os.Remove(cfgPath)
	}

	e.cmd = nil
	e.cancel = nil
	e.done = nil
	e.running = false
	e.configFile = ""
	e.tempConfig = false
	e.clashAddr = ""
	e.clashSecret = ""
	return nil
}

func (e *ExternalEngine) writeConfigFileLocked(data []byte) (string, bool, error) {
	if e.workDir != "" {
		if err := os.MkdirAll(e.workDir, 0o755); err != nil {
			return "", false, fmt.Errorf("create work dir: %w", err)
		}
		path := filepath.Join(e.workDir, "sing-box.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return "", false, fmt.Errorf("write external config: %w", err)
		}
		return path, false, nil
	}

	tmp, err := os.CreateTemp("", "sub2proxy-run-*.json")
	if err != nil {
		return "", false, fmt.Errorf("create temp run config: %w", err)
	}
	path := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(path)
		return "", false, fmt.Errorf("write temp run config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(path)
		return "", false, fmt.Errorf("close temp run config: %w", err)
	}
	return path, true, nil
}

func ensureExternalClashAPI(configJSON []byte) ([]byte, string, string, error) {
	var raw map[string]any
	if err := json.Unmarshal(configJSON, &raw); err != nil {
		return nil, "", "", fmt.Errorf("parse config json: %w", err)
	}

	exp, _ := raw["experimental"].(map[string]any)
	if exp == nil {
		exp = make(map[string]any)
		raw["experimental"] = exp
	}
	clash, _ := exp["clash_api"].(map[string]any)
	if clash == nil {
		clash = make(map[string]any)
		exp["clash_api"] = clash
	}

	addr, _ := clash["external_controller"].(string)
	addr = strings.TrimSpace(addr)
	if addr == "" {
		var err error
		addr, err = AllocateLoopbackAddr()
		if err != nil {
			return nil, "", "", fmt.Errorf("allocate clash api port: %w", err)
		}
		clash["external_controller"] = addr
	}

	secret, _ := clash["secret"].(string)
	secret = strings.TrimSpace(secret)
	if secret == "" {
		secret = GenerateSecret(16)
		clash["secret"] = secret
	}

	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return nil, "", "", fmt.Errorf("encode config json: %w", err)
	}
	return encoded, addr, secret, nil
}

func streamProcessLogs(r io.Reader, secret string, cb LogCallback, capture func(string)) {
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(StripANSI(scanner.Text()))
		if line == "" {
			continue
		}
		redacted := RedactMessage(line, secret)
		if capture != nil {
			capture(redacted)
		}
		if cb != nil {
			cb(inferSingboxLogLevel(redacted), redacted)
		}
	}
}

func inferSingboxLogLevel(line string) string {
	if IsBenignCoreStreamClose(line) {
		return "debug"
	}
	upper := strings.ToUpper(line)
	switch {
	case strings.Contains(upper, "FATAL"), strings.Contains(upper, "PANIC"), strings.Contains(upper, "ERROR"):
		return "error"
	case strings.Contains(upper, "WARN"):
		return "warn"
	case strings.Contains(upper, "DEBUG"), strings.Contains(upper, "TRACE"):
		return "debug"
	default:
		return "info"
	}
}

func parseSingboxVersionOutput(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "sing-box version ") {
			return strings.TrimSpace(line[len("sing-box version "):])
		}
		return line
	}
	return ""
}
