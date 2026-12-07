package obfs

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
)

type ticketTestConn struct {
	net.Conn
	reader *bytes.Reader
	limit  int
	sent   bytes.Buffer
}

func (c *ticketTestConn) Read(b []byte) (int, error) {
	return c.reader.Read(b[:min(len(b), c.limit)])
}

func (c *ticketTestConn) Write(b []byte) (int, error) { return c.sent.Write(b) }

func TestTLS12TicketAuthenticatesMultipleServerRecords(t *testing.T) {
	ticket := newTLS12Ticket(&Base{Key: []byte("fixture-key")}).(*tls12Ticket)
	hello := make([]byte, 76)
	hello[0] = 0x02
	copy(hello[28:38], ticket.hmacSHA1(hello[6:28])[:10])
	var transcript bytes.Buffer
	record := func(kind byte, body []byte) {
		transcript.Write([]byte{kind, 3, 3})
		_ = binary.Write(&transcript, binary.BigEndian, uint16(len(body)))
		transcript.Write(body)
	}
	record(0x16, hello)
	record(0x16, []byte{0x04})
	record(0x14, []byte{1})
	record(0x16, make([]byte, 32))
	wire := transcript.Bytes()
	copy(wire[len(wire)-10:], ticket.hmacSHA1(wire[:len(wire)-10])[:10])
	packData(&transcript, []byte("application data"))

	for _, tc := range []struct {
		name  string
		limit int
	}{{"fragmented", 3}, {"coalesced", transcript.Len()}} {
		t.Run(tc.name, func(t *testing.T) {
			underlying := &ticketTestConn{reader: bytes.NewReader(transcript.Bytes()), limit: tc.limit}
			conn := &tls12TicketConn{Conn: underlying, tls12Ticket: ticket, handshakeStatus: 1}
			got, err := io.ReadAll(conn)
			if err != nil || string(got) != "application data" || underlying.sent.Len() == 0 {
				t.Fatalf("valid server handshake lost application data: %q, %v", got, err)
			}
		})
	}
}
