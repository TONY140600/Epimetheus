package report

import (
	"testing"

	"github.com/tony140600/epimetheus/internal/ledger"
)

func TestCompare(t *testing.T) {
	ev := func(hash, kind string, status, tok int) *ledger.Event {
		return &ledger.Event{RequestHash: hash, Kind: kind, EffectClass: ledger.ReadOnly,
			Metadata: ledger.Metadata{StatusCode: status, TokensIn: tok}}
	}
	a := []*ledger.Event{ev("x", ledger.KindToolCallCommitted, 200, 1000), ev("y", ledger.KindToolCallCommitted, 500, 0)}
	b := []*ledger.Event{ev("x", ledger.KindToolCallCommitted, 200, 1000), ev("z", ledger.KindToolCallRejected, 403, 0), ev("x", ledger.KindToolCallCommitted, 200, 0)}
	r := Compare("a", a, "b", b, 2, 0)
	if r[0].Errors != 1 || r[1].Errors != 0 || r[1].Stopped != 1 || len(r[0].Only) != 1 || len(r[1].Only) != 2 || r[0].Cost != 0.002 {
		t.Fatalf("%+v", r)
	}
}
