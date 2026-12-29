package samsara

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
)

// EnvMode names the setting a service passes to SetCallsMode: "off" sends
// nothing to Samsara, unset or "on" changes nothing.
const EnvMode = "SAMSARA_MODE"

const (
	modeOn  = "on"
	modeOff = "off"

	apiDomain = "samsara.com"
)

// ErrOff is what a Samsara call returns while the mode is "off".
var ErrOff = errors.New("Samsara is switched off in this environment")

var callsOff atomic.Bool

// IsOff reports whether Samsara calls are off in this process.
func IsOff() bool { return callsOff.Load() }

// SetCallsMode applies the value of EnvMode and logs it. Call it once at start,
// before anything can send a request. An unknown value is an error, so a typing
// mistake cannot leave the calls on.
func SetCallsMode(mode string, log *slog.Logger) error {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", modeOn:
		log.Info("Samsara calls are on")
		return nil
	case modeOff:
		if err := blockRequests(); err != nil {
			return err
		}
		callsOff.Store(true)
		log.Warn("Samsara calls are off: no request leaves this service", "setting", EnvMode)
		return nil
	default:
		return fmt.Errorf("%s=%q is not known: use %q, %q or leave it unset", EnvMode, mode, modeOn, modeOff)
	}
}

// blockRequests makes the default HTTP transport refuse Samsara addresses, so a
// service that sends its own requests is covered too. The Proxy hook is skipped
// for an HTTP/2 connection that is already open, so idle ones are closed. A
// client with its own transport is not covered.
func blockRequests() error {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return fmt.Errorf("switch Samsara calls off: default HTTP transport is %T", http.DefaultTransport)
	}
	next := transport.Proxy
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		if isSamsaraHost(req.URL.Hostname()) {
			return nil, ErrOff
		}
		if next == nil {
			return nil, nil
		}
		return next(req)
	}
	transport.CloseIdleConnections()
	return nil
}

// modeTransport checks the mode before every request of a Client, also of one
// built before the mode was set.
type modeTransport struct{}

func (modeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if IsOff() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrOff
	}
	return http.DefaultTransport.RoundTrip(req)
}

func isSamsaraHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == apiDomain || strings.HasSuffix(host, "."+apiDomain)
}
