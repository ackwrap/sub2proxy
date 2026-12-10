package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"

	box "github.com/sagernet/sing-box"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/include"
	sblog "github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	singjson "github.com/sagernet/sing/common/json"
)

// EmbeddedEngine runs stock github.com/sagernet/sing-box in-process.
type EmbeddedEngine struct {
	mu          sync.Mutex
	instance    *box.Box
	cancel      context.CancelFunc
	running     bool
	clashAddr   string
	clashSecret string
	logCB       LogCallback
}

// NewEmbeddedEngine creates an in-process sing-box engine forwarding redacted logs to logCB.
func NewEmbeddedEngine(logCB LogCallback) *EmbeddedEngine {
	return &EmbeddedEngine{
		logCB: logCB,
	}
}

// SetLogCallback updates the log callback for subsequent core instances.
func (e *EmbeddedEngine) SetLogCallback(cb LogCallback) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logCB = cb
}

func (e *EmbeddedEngine) Mode() string    { return "embedded" }
func (e *EmbeddedEngine) Version() string { return C.Version }

func (e *EmbeddedEngine) IsRunning() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running && e.instance != nil
}

func (e *EmbeddedEngine) ClashAPIAddr() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clashAddr
}

func (e *EmbeddedEngine) ClashAPISecret() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clashSecret
}

// Validate parses and constructs a sing-box Box instance and immediately closes it
// without calling Start(), so no network ports are opened during validation.
func (e *EmbeddedEngine) Validate(configJSON []byte) error {
	if len(configJSON) == 0 {
		return errors.New("empty sing-box config")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	boxCtx, opts, err := decodeEmbeddedOptions(ctx, configJSON)
	if err != nil {
		return err
	}
	prepareEmbeddedLogOptions(&opts)

	instance, err := box.New(box.Options{
		Context: boxCtx,
		Options: opts,
	})
	if err != nil {
		return err
	}
	_ = instance.Close()
	return nil
}

// Start creates and starts a new embedded sing-box instance.
func (e *EmbeddedEngine) Start(ctx context.Context, configJSON []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.running && e.instance != nil {
		return errors.New("embedded core is already running")
	}
	return e.startLocked(ctx, configJSON)
}

// Reload validates configJSON before stopping the current instance, then starts a fresh instance.
func (e *EmbeddedEngine) Reload(ctx context.Context, configJSON []byte) error {
	if err := e.Validate(configJSON); err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if err := e.stopLocked(); err != nil {
		return fmt.Errorf("stop previous embedded core: %w", err)
	}
	return e.startLocked(ctx, configJSON)
}

// Stop shuts down the running embedded sing-box instance.
func (e *EmbeddedEngine) Stop() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopLocked()
}

func (e *EmbeddedEngine) startLocked(ctx context.Context, configJSON []byte) error {
	if len(configJSON) == 0 {
		return errors.New("empty sing-box config")
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	// Use a dedicated lifetime context for the running Box so a short-lived
	// Start(ctx, ...) timeout does not prematurely kill the core after startup.
	boxLifetimeCtx, cancel := context.WithCancel(context.Background())
	boxCtx, opts, err := decodeEmbeddedOptions(boxLifetimeCtx, configJSON)
	if err != nil {
		cancel()
		return err
	}

	clashAddr, clashSecret, err := ensureEmbeddedClashAPI(&opts)
	if err != nil {
		cancel()
		return err
	}
	prepareEmbeddedLogOptions(&opts)

	instance, err := box.New(box.Options{
		Context: boxCtx,
		Options: opts,
	})
	if err != nil {
		cancel()
		return err
	}

	if e.logCB != nil {
		factory := instance.LogFactory()
		factory.AttachPlatformWriter(&embeddedLogWriter{
			level:  factory.Level(),
			emit:   e.logCB,
			secret: clashSecret,
		})
	}

	if err := instance.Start(); err != nil {
		_ = instance.Close()
		cancel()
		return err
	}

	e.instance = instance
	e.cancel = cancel
	e.running = true
	e.clashAddr = clashAddr
	e.clashSecret = clashSecret
	return nil
}

func (e *EmbeddedEngine) stopLocked() error {
	var err error
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	if e.instance != nil {
		err = e.instance.Close()
		e.instance = nil
	}
	e.running = false
	e.clashAddr = ""
	e.clashSecret = ""
	return err
}

func newEmbeddedDecodeContext(ctx context.Context) context.Context {
	return box.Context(
		ctx,
		include.InboundRegistry(),
		BuildOutboundRegistry(),
		BuildEndpointRegistry(),
		include.DNSTransportRegistry(),
		include.ServiceRegistry(),
		include.CertificateProviderRegistry(),
	)
}

func decodeEmbeddedOptions(ctx context.Context, data []byte) (context.Context, option.Options, error) {
	boxCtx := newEmbeddedDecodeContext(ctx)
	opts, err := singjson.UnmarshalExtendedContext[option.Options](boxCtx, data)
	if err != nil {
		return nil, option.Options{}, err
	}
	return boxCtx, opts, nil
}

func validateEmbeddedNodeOption(decodeCtx context.Context, rawMap map[string]any, isEndpoint bool) error {
	raw, err := singjson.Marshal(rawMap)
	if err != nil {
		return err
	}
	if isEndpoint {
		_, err = singjson.UnmarshalExtendedContext[option.Endpoint](decodeCtx, raw)
		return err
	}
	_, err = singjson.UnmarshalExtendedContext[option.Outbound](decodeCtx, raw)
	return err
}

func prepareEmbeddedLogOptions(opts *option.Options) {
	if opts.Log == nil {
		opts.Log = &option.LogOptions{Level: "info"}
	}
	// Never write directly to stdout/stderr when embedded (would corrupt Bubble Tea TUI).
	// Attaching PlatformWriter after box.New avoids triggering sing-box's implicit cache.db creation.
	opts.Log.Output = os.DevNull
	opts.Log.DisableColor = true
	opts.Log.Timestamp = false
}

func ensureEmbeddedClashAPI(opts *option.Options) (string, string, error) {
	if opts.Experimental == nil {
		opts.Experimental = new(option.ExperimentalOptions)
	}
	if opts.Experimental.ClashAPI == nil {
		opts.Experimental.ClashAPI = new(option.ClashAPIOptions)
	}
	clash := opts.Experimental.ClashAPI
	clash.ExternalUI = ""
	clash.ExternalUIDownloadURL = ""
	clash.ExternalUIDownloadDetour = ""

	if strings.TrimSpace(clash.ExternalController) == "" {
		addr, err := AllocateLoopbackAddr()
		if err != nil {
			return "", "", fmt.Errorf("allocate clash api port: %w", err)
		}
		clash.ExternalController = addr
	}
	if strings.TrimSpace(clash.Secret) == "" {
		clash.Secret = GenerateSecret(16)
	}
	return clash.ExternalController, clash.Secret, nil
}

type embeddedLogWriter struct {
	level  sblog.Level
	emit   LogCallback
	secret string
}

func (w *embeddedLogWriter) WriteMessage(level sblog.Level, message string) {
	if w.emit == nil {
		return
	}
	clean := strings.TrimSpace(StripANSI(message))
	if clean == "" {
		return
	}
	if IsBenignCoreStreamClose(clean) {
		level = sblog.LevelDebug
		if strings.HasPrefix(clean, "ERROR[") {
			clean = "DEBUG[" + clean[len("ERROR["):]
		}
	}
	if level > w.level {
		return
	}
	w.emit(sblog.FormatLevel(level), RedactMessage(clean, w.secret))
}

// AllocateLoopbackAddr picks an ephemeral available TCP loopback address (127.0.0.1:<port>).
func AllocateLoopbackAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

// GenerateSecret generates a cryptographically random hex string of 2*numBytes characters.
func GenerateSecret(numBytes int) string {
	if numBytes <= 0 {
		numBytes = 16
	}
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "sub2proxy-fallback-secret"
	}
	return hex.EncodeToString(buf)
}
