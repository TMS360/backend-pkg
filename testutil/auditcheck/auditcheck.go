// Package auditcheck is the CI gate behind DEV-5879 (BL §18.4-f Transparency
// protocol): every GraphQL Mutation resolver in a service must either
// transitively emit a central Activity log event (via transaction manager
// Event/Publish, an audit publisher, or outbox) or declare an explicit
// exemption with a non-empty reason.
//
// A service calls Check from one test in its tests/ tree:
//
//	func TestMutationAuditCoverage(t *testing.T) {
//		findings, err := auditcheck.Check("../..", auditExemptMutations)
//		require.NoError(t, err)
//		assert.Empty(t, findings)
//	}
package auditcheck

import (
	"fmt"
	"sort"
	"strings"
)

// FindingKind classifies a mutation audit coverage violation.
type FindingKind string

const (
	// KindUnaudited reports a GraphQL mutation resolver that neither reaches an
	// audit emitter nor appears in the exemption map.
	KindUnaudited FindingKind = "unaudited"
	// KindBlankReason reports an exemption map entry whose reason is empty or
	// whitespace-only.
	KindBlankReason FindingKind = "blank_reason"
	// KindStaleExemption reports an exemption map entry whose mutation no
	// longer exists on the service's mutationResolver.
	KindStaleExemption FindingKind = "stale_exemption"
)

// Finding describes one mutation audit coverage violation.
type Finding struct {
	Mutation string
	Kind     FindingKind
	File     string
	Line     int
	Message  string
}

// String formats a finding for test failure output.
func (f Finding) String() string {
	if f.File != "" {
		return fmt.Sprintf("[%s] %s (%s:%d): %s", f.Kind, f.Mutation, f.File, f.Line, f.Message)
	}
	return fmt.Sprintf("[%s] %s: %s", f.Kind, f.Mutation, f.Message)
}

// Check scans the Go service rooted at root using go/parser and go/ast, builds
// a transitive call graph across its packages, and verifies that every exported
// method on mutationResolver either reaches a central audit/outbox emitter or
// is listed in exempt with a non-empty reason.
//
// It returns findings for unaudited mutations, blank exemption reasons, and
// stale exemption entries pointing to deleted mutations. Findings are sorted
// deterministically by Kind, Mutation, File, and Line.
func Check(root string, exempt map[string]string) ([]Finding, error) {
	idx, err := buildIndex(root)
	if err != nil {
		return nil, fmt.Errorf("auditcheck: index %s: %w", root, err)
	}

	mutations := idx.mutationResolvers()
	mutationSet := make(map[string]struct{}, len(mutations))
	for _, m := range mutations {
		mutationSet[m.key.name] = struct{}{}
	}

	var findings []Finding
	findings = append(findings, checkExemptions(exempt, mutationSet)...)

	reachCache := make(map[funcKey]bool, len(idx.funcs))
	for _, m := range mutations {
		if idx.reachesAudit(m.key, reachCache) {
			continue
		}
		if _, ok := exempt[m.key.name]; ok {
			continue
		}
		findings = append(findings, Finding{
			Mutation: m.key.name,
			Kind:     KindUnaudited,
			File:     m.file,
			Line:     m.line,
			Message:  "mutation neither emits an Activity log event nor is listed in auditExemptMutations",
		})
	}

	sortFindings(findings)
	return findings, nil
}

func checkExemptions(exempt map[string]string, mutations map[string]struct{}) []Finding {
	var out []Finding
	for name, reason := range exempt {
		if strings.TrimSpace(reason) == "" {
			out = append(out, Finding{
				Mutation: name,
				Kind:     KindBlankReason,
				Message:  "exemption reason must not be blank",
			})
		}
		if _, exists := mutations[name]; !exists {
			out = append(out, Finding{
				Mutation: name,
				Kind:     KindStaleExemption,
				Message:  "exempt mutation does not exist on mutationResolver (remove stale entry)",
			})
		}
	}
	return out
}

func sortFindings(findings []Finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Kind != findings[j].Kind {
			return findings[i].Kind < findings[j].Kind
		}
		if findings[i].Mutation != findings[j].Mutation {
			return findings[i].Mutation < findings[j].Mutation
		}
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		return findings[i].Line < findings[j].Line
	})
}
