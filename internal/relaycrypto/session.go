package relaycrypto

import (
	"errors"
	"sync"
	"sync/atomic"

	"github.com/flynn/noise"
)

const (
	// MaxFrameLen is the largest encrypted frame: Noise's 65535-byte message
	// limit, which keeps every frame under the relay's 64 KiB cap.
	MaxFrameLen = noise.MaxMsgLen
	tagLen      = 16
	// MaxPlaintextLen is the largest payload one frame can carry.
	MaxPlaintextLen = MaxFrameLen - tagLen
)

var (
	ErrFrameTooLarge = errors.New("relaycrypto: frame larger than 64 KiB")
	ErrFrameAuth     = errors.New("relaycrypto: frame failed authentication (tampered, replayed, reordered or reflected)")
	ErrSessionClosed = errors.New("relaycrypto: session closed")
)

// Session is one direction pair of Noise transport CipherStates. Nonces are
// implicit counters, so frames must arrive exactly once and in order (the
// WebSocket gives that); anything else fails authentication. Any failure on
// Open closes the session: fail closed, start a new handshake.
type Session struct {
	sendMu sync.Mutex
	send   *noise.CipherState
	recvMu sync.Mutex
	recv   *noise.CipherState

	closed    atomic.Bool
	closeOnce sync.Once
	onClose   func()

	handshakeHash []byte
	deviceHash    string
}

func newSession(send, recv *noise.CipherState, h []byte, deviceHash string) *Session {
	return &Session{send: send, recv: recv, handshakeHash: clone(h), deviceHash: deviceHash}
}

// Seal encrypts one frame.
func (s *Session) Seal(plaintext []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintextLen {
		return nil, ErrFrameTooLarge
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.closed.Load() {
		return nil, ErrSessionClosed
	}
	return s.send.Encrypt(nil, nil, plaintext)
}

// Open authenticates and decrypts the next frame.
func (s *Session) Open(frame []byte) ([]byte, error) {
	s.recvMu.Lock()
	defer s.recvMu.Unlock()
	if s.closed.Load() {
		return nil, ErrSessionClosed
	}
	if len(frame) > MaxFrameLen {
		s.Close()
		return nil, ErrFrameTooLarge
	}
	pt, err := s.recv.Decrypt(nil, nil, frame)
	if err != nil {
		s.Close()
		return nil, ErrFrameAuth
	}
	return pt, nil
}

// Close ends the session; later Seal/Open return ErrSessionClosed.
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		if s.onClose != nil {
			s.onClose()
		}
	})
}

// HandshakeHash is the Noise handshake hash h (channel binding).
func (s *Session) HandshakeHash() []byte { return clone(s.handshakeHash) }

// DeviceHash names the device on the other end (server side) or this
// device (device side).
func (s *Session) DeviceHash() string { return s.deviceHash }
