package budget

import (
	"errors"
	"testing"

	"github.com/spawn08/chronos/engine/model"
)

func TestFreeHandSolPricing(t *testing.T) {
	p, err := PriceForModel("gpt-6.2-sol")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input int
		want  Microdollars
	}{{16900, 16300}, {272000, 526500}, {272001, 1052504}} {
		u := model.Usage{PromptTokens: tc.input, CacheReadInPrompt: true, CacheReadTokens: 10000, CacheCreationTokens: 1000, CompletionTokens: 100}
		got, err := p.IncurredCost(u)
		if err != nil || got != tc.want {
			t.Fatalf("price for %+v = %d, %v; want %d", u, got, err, tc.want)
		}
	}
}

func TestUSDCapChangesPreserveSpendAndReservations(t *testing.T) {
	tracker := NewTracker(0, 0)
	tracker.RestoreCost("s", SessionCost{SpentMicrodollars: 100})
	id, err := tracker.Reserve("s", "gpt-6.2-sol", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	tracker.SetUSDCap(1100)
	if _, err = tracker.Reserve("s", "gpt-6.2-sol", 0, 1); !errors.Is(err, ErrUSDBudgetExceeded) {
		t.Fatalf("expected cap refusal: %v", err)
	}
	if err = tracker.ReconcileUsage(id, model.Usage{CompletionTokens: 40}); err != nil {
		t.Fatal(err)
	}
	tracker.SetUSDCap(0)
	if got := tracker.Cost("s"); got.SpentMicrodollars != 500 || got.ReservedMicrodollars != 0 {
		t.Fatalf("cost = %+v", got)
	}
}

func TestSettlementReturnsOnlyThisCallAtAdmissionRates(t *testing.T) {
	tr := NewTracker(0, 0)
	prior := tr.RecordUnpriced("s", model.Usage{PromptTokens: 100, CacheReadTokens: 80, CacheReadInPrompt: true})
	if prior != (SessionCost{InputTokens: 20, CacheReadTokens: 80, UnpricedCalls: 1}) {
		t.Fatalf("unpriced delta: %+v", prior)
	}
	const name = "claude-sonnet-4-6"
	id, err := tr.Reserve("s", name, 2000, 10)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := NewModelPrice(USDRates{Input: 1, Output: 1})
	if err != nil {
		t.Fatal(err)
	}
	SetCatalogPrices(map[string]ModelPrice{name: updated})
	t.Cleanup(func() { SetCatalogPrices(nil) })
	// Equivalent to 200 uncached, 800 read, 600 short and 400 long writes.
	delta, err := tr.SettleUsage(id, model.Usage{PromptTokens: 2000, CacheReadInPrompt: true, CacheReadTokens: 800, CacheCreationTokens: 1000, CacheCreation1hTokens: 400, CompletionTokens: 10})
	if err != nil {
		t.Fatal(err)
	}
	want := SessionCost{InputTokens: 200, CacheReadTokens: 800, CacheCreationTokens: 1000, OutputTokens: 10, SpentMicrodollars: 600 + 240 + 2250 + 2400 + 150}
	if delta != want {
		t.Fatalf("settled delta = %+v, want %+v", delta, want)
	}
}
