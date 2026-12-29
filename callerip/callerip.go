// Package callerip decides what a caller address may be used for: which
// addresses are our own network, and which key a per-address limit counts.
package callerip

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"time"
)

// carrierNAT is the shared address space (RFC 6598), used between containers
// and hosts, never by a caller on the internet.
var carrierNAT = netip.MustParsePrefix("100.64.0.0/10")

// IsInternal reports whether ip belongs to our own network (loopback, private,
// link-local, unspecified, shared address space) rather than to a caller on the
// internet. The ranges are fixed here: no header or setting adds to them. Text
// that is not an address is not internal.
func IsInternal(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	return err == nil && isInternal(addr.Unmap())
}

func isInternal(addr netip.Addr) bool {
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsUnspecified() || carrierNAT.Contains(addr)
}

// LimitKey returns the part of a limit key that names the caller. An IPv6
// caller holds a whole /64, so the /64 is counted, not the single address.
//
// ok is false when the caller is not known: no address, or one of our own. Such
// calls must not be counted under one key, or every caller would share it. That
// happens to callers inside our network and when the proxies in front change, so
// it is logged under the name of the limit.
func LimitKey(ctx context.Context, limit, ip string) (key string, ok bool) {
	addr, err := netip.ParseAddr(ip)
	if err != nil || isInternal(addr.Unmap()) {
		logUnknown(ctx, limit, ip)
		return "", false
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String(), true
	}
	return netip.PrefixFrom(addr, 64).Masked().String(), true
}

// unknownLogged holds, per limit, when the line below was last written.
var unknownLogged = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// logUnknown writes at most one line a minute per limit. limit is a fixed name
// from the code, never something the caller sent.
func logUnknown(ctx context.Context, limit, ip string) {
	unknownLogged.Lock()
	due := time.Since(unknownLogged.at[limit]) >= time.Minute
	if due {
		unknownLogged.at[limit] = time.Now()
	}
	unknownLogged.Unlock()
	if due {
		slog.WarnContext(ctx, "caller address is not known, the limit per address does not apply",
			"limit", limit, "address", ip)
	}
}
