package observability

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/getsentry/sentry-go"
)

const maxFingerprintValueRunes = 1024

var (
	// Primitives Bugsink v2 already normalizes. Masked first so messages that
	// only carry normal UUIDs or ISO dates keep an empty fingerprint and stay
	// attached to their existing Bugsink issues.
	reUUID    = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reISODate = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)?\b`)

	// Dynamic tokens Bugsink v2 misses — each causes Bugsink to mint a new
	// ERR-N issue on every occurrence when left in the default grouping key.
	reJSONDynamicID = regexp.MustCompile(`"(request_id|requestId|trace_id|traceId|correlation_id|correlationId|event_id|eventId)"\s*:\s*"[^"]+"`)
	reKVDynamicID   = regexp.MustCompile(`\b(request_id|requestId|trace_id|traceId|correlation_id|correlationId)=[A-Za-z0-9_.:/-]+`)
	reGoDuration    = regexp.MustCompile(`\b(?:\d+h\d+m(?:\d+(?:\.\d+)?s)?|\d+m\d+(?:\.\d+)?s|\d+\.\d+(?:ns|µs|us|ms|s|m|h))\b`)
	rePrefixID      = regexp.MustCompile(`\b(?:txn|req|cus|sub|inv|evt|ch|pi|msg|ord|shp|trp)_[A-Za-z0-9]{6,}\b`)
	reSharedSvcHost = regexp.MustCompile(`\bshared-svc-[a-z0-9]+(?:-[a-z0-9]+)*\b`)
	reHyphenID      = regexp.MustCompile(`\b(?:DEV|LOAD|TRIP|WO|TEST)[A-Za-z0-9]*(?:-[A-Za-z0-9]+)+\b`)
	reTruncUUID     = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}(?:-[0-9a-f]{0,4})?(?:…|\.\.\.)`)
	reAlnumToken    = regexp.MustCompile(`\b[A-Za-z0-9]{8,}\b`)

	// Remaining primitives normalized only once a missed dynamic token triggered
	// a custom fingerprint (since explicit fingerprints bypass Bugsink v2).
	reIPv4           = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reEnglishDate    = regexp.MustCompile(`\b(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+\d{1,2},\s+\d{4}\b`)
	reSimpleDuration = regexp.MustCompile(`\b\d+(?:ns|µs|us|ms|s|m|h)\b`)
	reFloat          = regexp.MustCompile(`\b\d+\.\d+\b`)
	reInt            = regexp.MustCompile(`\b\d+\b`)
)

// beforeSend runs on every outbound Sentry/Bugsink event: strips the internal
// gateway header, marks Go module frames as non-in-app, and computes a
// normalized fingerprint whenever Bugsink's default grouper would split on a
// dynamic ID or Go duration.
func beforeSend(event *sentry.Event, hint *sentry.EventHint) *sentry.Event {
	event = dropGatewayHeader(event, hint)
	if event == nil {
		return nil
	}
	markModuleFramesNotInApp(event)
	normalizeDefaultFingerprint(event)
	return event
}

// markModuleFramesNotInApp marks stack frames loaded from /go/pkg/mod/ (such as
// backend-pkg and gqlgen) as library code so Bugsink highlights our service
// frames and module version bumps don't clutter stacktraces.
func markModuleFramesNotInApp(event *sentry.Event) {
	for i := range event.Exception {
		markStackFrames(event.Exception[i].Stacktrace)
	}
	for i := range event.Threads {
		markStackFrames(event.Threads[i].Stacktrace)
	}
}

func markStackFrames(st *sentry.Stacktrace) {
	if st == nil {
		return
	}
	for i := range st.Frames {
		if strings.HasPrefix(st.Frames[i].AbsPath, "/go/pkg/mod/") {
			st.Frames[i].InApp = false
		}
	}
}

// normalizeDefaultFingerprint assigns a stable normalized fingerprint when no
// explicit fingerprint was set and the main exception message carries a dynamic
// token that Bugsink v2 fails to parameterize. Raw exception text is never
// modified.
func normalizeDefaultFingerprint(event *sentry.Event) {
	if len(event.Fingerprint) > 0 || len(event.Exception) == 0 {
		return
	}
	ex := event.Exception[len(event.Exception)-1]
	if ex.Value == "" {
		return
	}
	normalized, changed := normalizeExceptionValueForFingerprint(ex.Value)
	if !changed {
		return
	}
	exType := ex.Type
	if exType == "" {
		exType = "Error"
	}
	event.Fingerprint = []string{exType, normalized}
}

func normalizeExceptionValueForFingerprint(raw string) (string, bool) {
	trimmed := trimToGroupingWindow(raw)
	base := reUUID.ReplaceAllString(trimmed, "<uuid>")
	base = reISODate.ReplaceAllString(base, "<date>")

	scrubbed := scrubMissedDynamicTokens(base)
	if scrubbed == base {
		return "", false
	}

	out := reIPv4.ReplaceAllString(scrubbed, "<ip>")
	out = reEnglishDate.ReplaceAllString(out, "<date>")
	out = reSimpleDuration.ReplaceAllString(out, "<duration>")
	out = reFloat.ReplaceAllString(out, "<float>")
	out = reInt.ReplaceAllString(out, "<int>")
	return out, true
}

func scrubMissedDynamicTokens(s string) string {
	s = reJSONDynamicID.ReplaceAllString(s, `"$1":"<id>"`)
	s = reKVDynamicID.ReplaceAllString(s, `$1=<id>`)
	s = reGoDuration.ReplaceAllString(s, "<duration>")
	s = rePrefixID.ReplaceAllString(s, "<id>")
	s = reSharedSvcHost.ReplaceAllString(s, "<host>")
	s = reHyphenID.ReplaceAllString(s, "<id>")
	s = reTruncUUID.ReplaceAllString(s, "<uuid>…")
	s = reAlnumToken.ReplaceAllStringFunc(s, scrubMixedAlnum)
	return s
}

func scrubMixedAlnum(tok string) string {
	var letters, digits int
	for _, r := range tok {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsDigit(r):
			digits++
		}
	}
	if letters >= 1 && digits >= 2 {
		return "<id>"
	}
	return tok
}

// trimToGroupingWindow matches Bugsink v2's 1024-char and 2-non-empty-line
// window so trailing truncated payloads produce identical keys.
func trimToGroupingWindow(s string) string {
	runes := []rune(s)
	if len(runes) > maxFingerprintValueRunes {
		s = string(runes[:maxFingerprintValueRunes])
	}
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, 2)
	for _, ln := range lines {
		if strings.TrimSpace(ln) != "" {
			kept = append(kept, ln)
			if len(kept) == 2 {
				break
			}
		}
	}
	joined := strings.Join(kept, "\n")
	if joined != s {
		return joined + "..."
	}
	return joined
}
