package relayclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/coder/websocket"
)

// LoadOrCreateKey returns the 64-hex server key stored at path, creating it
// (0600, crypto/rand) on first use. A key file readable by others, or one that
// is not 64 lowercase hex characters, is refused rather than repaired. The
// key is never logged.
func LoadOrCreateKey(path string) (string, error) {
	if path == "" {
		return "", errors.New("relay key: no path")
	}
	if k, err := readKey(path); err == nil || !errors.Is(err, os.ErrNotExist) {
		return k, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("relay key: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("relay key: %w", err)
	}
	key := hex.EncodeToString(raw)
	// Write the whole key to a temp file (0600), then hard-link it into place.
	// The link appears complete or not at all and never replaces an existing
	// file, so a concurrent start never reads a half-written key.
	f, err := os.CreateTemp(filepath.Dir(path), ".relay-key-*")
	if err != nil {
		return "", fmt.Errorf("relay key: %w", err)
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(key + "\n"); err != nil {
		f.Close()
		return "", fmt.Errorf("relay key: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("relay key: %w", err)
	}
	if err := os.Link(f.Name(), path); errors.Is(err, os.ErrExist) { // another start won the race
		return readKey(path)
	} else if err != nil {
		return "", fmt.Errorf("relay key: %w", err)
	}
	return key, nil
}

func readKey(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("relay key: not a regular file")
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("relay key: %s is readable by others; chmod 600 it", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	k := strings.TrimSpace(string(b))
	if !hex64Re.MatchString(k) {
		return "", fmt.Errorf("relay key: %s is not 64 lowercase hex characters", path)
	}
	return k, nil
}

type wsConn struct{ c *websocket.Conn }

func (w wsConn) Read(ctx context.Context) (MsgType, []byte, error) {
	t, b, err := w.c.Read(ctx)
	if err != nil {
		return 0, nil, err
	}
	if t == websocket.MessageText {
		return Text, b, nil
	}
	return Binary, b, nil
}

func (w wsConn) Write(ctx context.Context, t MsgType, b []byte) error {
	mt := websocket.MessageBinary
	if t == Text {
		mt = websocket.MessageText
	}
	return w.c.Write(ctx, mt, b)
}

func (w wsConn) Close() error { return w.c.CloseNow() }

// dialWebSocket is the real DialFunc. The read limit makes the library itself
// close a connection that sends more than a 64 KiB payload plus its id.
func dialWebSocket(ctx context.Context, url string, h http.Header) (Conn, error) {
	// No redirects: the server key header must only ever go to the host the
	// operator named.
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: h, HTTPClient: hc})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(MaxFrame + 4)
	return wsConn{c}, nil
}
