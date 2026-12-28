package report

import (
	"fmt"
	"strings"

	"github.com/tony140600/epimetheus/internal/ledger"
)

// Side sums up one branch, including the history it inherited.
type Side struct {
	Name      string   `json:"name"`
	Calls     int      `json:"calls"`
	Writes    int      `json:"writes"`
	Errors    int      `json:"errors"`  // failed, or answered with status >= 400
	Stopped   int      `json:"stopped"` // rejected, timed out or canceled
	TokensIn  int      `json:"tokens_in"`
	TokensOut int      `json:"tokens_out"`
	LatencyMS int64    `json:"latency_ms"`
	Cost      float64  `json:"cost"`
	Only      []string `json:"only"` // calls the other branch did not make
}

func side(name string, events []*ledger.Event) (Side, map[string]int) {
	s, seen := Side{Name: name, Only: []string{}}, map[string]int{}
	for _, e := range events {
		if strings.HasPrefix(e.Kind, "COMPENSATION") {
			continue
		}
		m := e.Metadata
		s.Calls++
		if e.EffectClass != ledger.ReadOnly {
			s.Writes++
		}
		switch {
		case strings.HasSuffix(e.Kind, "REJECTED"), strings.HasSuffix(e.Kind, "TIMEOUT"), strings.HasSuffix(e.Kind, "CANCELED"):
			s.Stopped++
		case strings.HasSuffix(e.Kind, "FAILED"), m.StatusCode >= 400:
			s.Errors++
		}
		s.TokensIn += m.TokensIn
		s.TokensOut += m.TokensOut
		s.LatencyMS += m.LatencyMS
		seen[e.RequestHash]++
	}
	return s, seen
}

// only lists the calls of events that have no counterpart in other.
func only(events []*ledger.Event, other map[string]int) []string {
	out := []string{}
	for _, e := range events {
		if strings.HasPrefix(e.Kind, "COMPENSATION") {
			continue
		}
		if other[e.RequestHash] > 0 {
			other[e.RequestHash]--
			continue
		}
		out = append(out, fmt.Sprintf("#%d %s %s", e.Seq, e.Metadata.Method, e.Metadata.Path))
	}
	return out
}

// Compare puts two histories side by side. Prices are per million tokens; 0 means no cost.
func Compare(nameA string, a []*ledger.Event, nameB string, b []*ledger.Event, priceIn, priceOut float64) [2]Side {
	sa, ha := side(nameA, a)
	sb, hb := side(nameB, b)
	sa.Only, sb.Only = only(a, hb), only(b, ha)
	for _, s := range []*Side{&sa, &sb} {
		s.Cost = (float64(s.TokensIn)*priceIn + float64(s.TokensOut)*priceOut) / 1e6
	}
	return [2]Side{sa, sb}
}
