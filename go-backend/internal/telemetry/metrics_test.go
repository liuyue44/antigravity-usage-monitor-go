package telemetry

import (
	"math"
	"testing"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/settings"
)

func TestWeightedSpeedTTFTAndPhaseCost(t *testing.T) {
	catalog:=&settings.Catalog{Aliases:map[string]string{"model_placeholder_m1":"gemini-test"},
		Prices:map[string]settings.Price{"gemini-test":{
			Rates:settings.Rates{Input:2,Cache:.5,Output:10},Short:"test",Family:"Gemini",
			Phases:[]settings.Phase{{From:3000,Rates:settings.Rates{Input:4,Cache:1,Output:20}}},
		}}}
	firstTTFT,secondTTFT:=.4,1.2
	a:=ledger.Step{Model:"MODEL_PLACEHOLDER_M1",Created:1000,Flags:ledger.Complete,Input:100,Cached:300,Output:100,TTFT:&firstTTFT}
	b:=ledger.Step{Model:"MODEL_PLACEHOLDER_M1",Created:3000,Flags:ledger.Complete,Input:100,Cached:100,Output:300,Thinking:60,TTFT:&secondTTFT}
	b.Detail=obj{"reportedContextLimitTokens":1000,"contextBreakdown":obj{"messagesTokens":60,"systemPromptTokens":40}}
	ledger.Timing(&a,2000);ledger.Timing(&b,7000)
	got:=Summarize([]ledger.Step{a,b},catalog,settings.Defaults())
	if n:=jsonx.Num(got["avgTokPerSec"]);n!=80 {t.Errorf("average TPS=%v, want 400 / 5",n)}
	if n:=jsonx.Num(jsonx.Obj(got["ttftSummary"])["avgSec"]);n!=.8 {t.Errorf("average TTFT=%v",n)}
	if n:=jsonx.Num(got["sessionCacheHitPct"]);n!=66.7 {t.Errorf("cache hit=%v",n)}
	if n:=jsonx.Num(got["sessionCostUsd"]);math.Abs(n-.0078)>1e-10 {t.Errorf("cost=%v",n)}
	if n:=jsonx.Num(got["latestStepCostUsd"]);math.Abs(n-.0065)>1e-10 {t.Errorf("phase cost=%v",n)}
	ctx:=jsonx.Obj(got["context"])
	if jsonx.Int(ctx["totalTokens"])!=500 || jsonx.Int(ctx["assistantTokens"])!=300 ||
		jsonx.Int(ctx["userInputTokens"])!=120 || jsonx.Int(ctx["systemPromptTokens"])!=80 || jsonx.Num(ctx["usedPct"])!=50 {
		t.Errorf("context should align ten channels to usage: %v",ctx)
	}
	pending:=ledger.Step{Model:b.Model,Created:5000,Input:100}
	got=Summarize([]ledger.Step{a,b,pending},catalog,settings.Defaults())
	if got["latestTokPerSec"]!=nil || got["latestTtftSec"]!=nil || got["lastKnownTtftSec"]!=secondTTFT {
		t.Errorf("an unfinished model call must keep its missing timing separate from the last known TTFT: %v",got)
	}
}
