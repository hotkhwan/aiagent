package relaycrypto

import (
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// The pairing link fragment (V6 relay slice "pairlink"). One canonical spelling, shared as known answers with
// the browser parser (internal/relaycrypto/testdata/pairlink.json, read by both test suites):
//
//	v=1&s=<serverId, 26 chars>&k=<base64url of X25519 public || Ed25519 public, 86 chars>&t=<pair_ ticket, 48 chars>&r=<relay origin>
//
// Fixed field order, no percent-encoding, no padding. The ticket is the IKpsk2 pre-shared key: the only secret.
// The link never carries the root or any token. About 190 to 230 characters in all.

var (
	pairLinkTicketRE = regexp.MustCompile(`^pair_[A-Za-z0-9_-]{43}$`)
	pairLinkHostRE   = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?|[0-9a-f:]+)$`)
)

// PairLinkRelayOrigin checks a relay origin for a link: wss://host[:port], or ws:// to a loopback host only; no
// path, query, credentials, or any character the page's CSP or a URL parser could read differently. It returns
// the origin unchanged.
func PairLinkRelayOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("relaycrypto: relay origin is not a plain ws(s) origin")
	}
	host := u.Hostname()
	if !pairLinkHostRE.MatchString(host) {
		return "", errors.New("relaycrypto: relay host")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", errors.New("relaycrypto: relay port")
		}
	}
	loop := host == "localhost" || host == "127.0.0.1" || host == "::1"
	switch u.Scheme {
	case "wss":
	case "ws":
		if !loop {
			return "", errors.New("relaycrypto: ws:// only to a loopback host")
		}
	default:
		return "", errors.New("relaycrypto: relay origin must be wss://")
	}
	h := host
	if strings.Contains(host, ":") {
		h = "[" + host + "]"
	}
	canon := u.Scheme + "://" + h
	if port != "" {
		canon += ":" + port
	}
	if canon != raw {
		return "", errors.New("relaycrypto: relay origin is not in canonical form")
	}
	return raw, nil
}

// PairLinkFragment builds the fragment (without '#'). The server id is derived from both public keys here, so
// a link cannot name a different server than its keys.
func PairLinkFragment(x25519Pub, ed25519Pub []byte, ticket, relayOrigin string) (string, error) {
	if len(x25519Pub) != keyLen || len(ed25519Pub) != keyLen {
		return "", errors.New("relaycrypto: server public keys must be 32 bytes each")
	}
	if !pairLinkTicketRE.MatchString(ticket) {
		return "", errors.New("relaycrypto: not a pairing ticket")
	}
	r, err := PairLinkRelayOrigin(relayOrigin)
	if err != nil {
		return "", err
	}
	k := make([]byte, 0, 2*keyLen)
	k = append(append(k, x25519Pub...), ed25519Pub...)
	return "v=1&s=" + ServerID(x25519Pub, ed25519Pub) + "&k=" + base64.RawURLEncoding.EncodeToString(k) +
		"&t=" + ticket + "&r=" + r, nil
}
