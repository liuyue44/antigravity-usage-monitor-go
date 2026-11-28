package telemetry

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/ledger"
	"usage-monitor/internal/settings"
)

func TestConsumptionCacheTracksLedgerRevision(t *testing.T) {
	ctx := context.Background()
	db, err := ledger.Open(ctx, filepath.Join(t.TempDir(), "ledger.sqlite"))
	if err != nil { t.Fatal(err) }
	defer db.Close()
	b := Builder{store: db}
	now := time.Now()
	c := ledger.Summary{ID: "active", Created: now.Add(-time.Hour).UnixMilli()}
	step := ledger.Step{Created: c.Created, Input: 12}
	put := func() {
		t.Helper()
		if err := db.Put(ctx, c, []ledger.Step{step}); err != nil { t.Fatal(err) }
	}
	put()
	key := usageKey{rev: db.Revision(ctx), active: c.ID, rangeKey: "all", minute: now.Unix()/60}
	index, roots := map[string]ledger.Summary{c.ID: c}, map[string]string{c.ID: c.ID}
	read := func() obj {
		t.Helper()
		r, err := b.cachedConsumption(ctx, key, index, roots, Options{Range: "all"},
			quotaState{}, nil, newResolver(&settings.Catalog{}, nil), now)
		if err != nil { t.Fatal(err) }
		return jsonx.Obj(r.value["account"])
	}
	read()["totalTokens"] = 999
	step.Input = 24
	put()
	if got := jsonx.Int(read()["totalTokens"]); got != 12 {
		t.Fatalf("unchanged revision should reuse an isolated snapshot, got %d tokens", got)
	}
	key.rev = db.Revision(ctx)
	if got := jsonx.Int(read()["totalTokens"]); got != 24 {
		t.Fatalf("new revision should read the updated accounting rows, got %d tokens", got)
	}
}
