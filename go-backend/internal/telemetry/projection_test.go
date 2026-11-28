package telemetry

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/settings"
)

func TestActiveConversationSeparatesNewestFirstDisplaySteps(t *testing.T) {
	ctx := context.Background()
	store, err := ledger.Open(ctx, filepath.Join(t.TempDir(), "trajectory_store.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	newStep := func(index int, created int64, tokens int64) ledger.Step {
		ttft := 6.6155
		s := ledger.Step{Index: index, Created: created, Model: "test-model", Input: tokens, Output: 100,
			Flags: ledger.Complete, TTFT: &ttft, Detail: obj{"contextBreakdown": obj{"privateDetail": strings.Repeat("x", 16384)},
				"turnPrompt": strings.Repeat("p", 500)}}
		ledger.Timing(&s, created+8000)
		return s
	}
	main, sub := ledger.Summary{ID: "main"}, ledger.Summary{ID: "sub", ParentID: "main"}
	if err := store.Put(ctx, main, []ledger.Step{newStep(3, 2000, 15211), newStep(11, 2000, 15211)}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, sub, []ledger.Step{newStep(17, 1500, 15211)}); err != nil {
		t.Fatal(err)
	}
	catalog := &settings.Catalog{Prices: map[string]settings.Price{"test-model": {Rates: settings.Rates{Input: 1, Output: 1}}}}
	b := Builder{store: store}
	out, _, err := b.activeConversation(ctx, map[string]ledger.Summary{"main": main, "sub": sub},
		map[string]string{"main": "main", "sub": "main"}, "main", newResolver(catalog, nil), settings.Defaults(), true, true)
	if err != nil {
		t.Fatal(err)
	}
	steps, _ := out["recentSteps"].([]obj)
	if len(steps) != 2 || jsonx.Int(steps[0]["stepIndex"]) != 11 || jsonx.Int(steps[1]["stepIndex"]) != 3 {
		t.Fatalf("root steps must contain the main agent in newest-first order: %v", steps)
	}
	if steps[0]["contextBreakdown"] != nil || jsonx.Num(steps[0]["costUsd"]) != .0153 ||
		jsonx.Num(steps[0]["inCostUsd"]) != .0152 || jsonx.Num(steps[0]["ttftSec"]) != 6.6155 ||
		steps[0]["turnPrompt"] != strings.Repeat("p", 179)+"…" {
		t.Fatalf("display projection leaked details or precision: cost=%v in=%v ttft=%v",
			steps[0]["costUsd"], steps[0]["inCostUsd"], steps[0]["ttftSec"])
	}
	agents := out["agents"].([]obj)
	subSteps, _ := agents[1]["recentSteps"].([]obj)
	agg := jsonx.Obj(out["aggregated"])
	if agents[0]["recentSteps"] != nil || agg["recentSteps"] != nil || len(subSteps) != 1 ||
		subSteps[0]["agentCascadeId"] != "sub" || jsonx.Int(agg["stepCount"]) != 3 ||
		jsonx.Num(out["sessionCostUsd"]) != .03 || jsonx.Num(agg["sessionCostUsd"]) != .05 ||
		jsonx.Num(out["latestTokPerSec"]) != 12.5 || jsonx.Num(out["latestTtftSec"]) != 6.6155 {
		t.Fatalf("unexpected main, subagent, or combined data: main=%v aggregate=%v", out["stepCount"], agg["stepCount"])
	}
}
