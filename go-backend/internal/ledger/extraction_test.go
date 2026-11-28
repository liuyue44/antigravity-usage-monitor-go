package ledger

import (
	"context"
	"math"
	"path/filepath"
	"testing"

	"usage-monitor/internal/jsonx"
)

func TestSQLiteSharedGeneratorIsNotABillableStep(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "conversation.db")
	db, err := sqliteOpen(file, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, stmt := range []string{
		"CREATE TABLE steps(idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, metadata BLOB, step_payload BLOB)",
		"CREATE TABLE gen_metadata(idx INTEGER PRIMARY KEY, data BLOB)",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	usage := func(input, cache, output uint64) []byte {
		return join(varint(1, 1535), varint(2, input), varint(3, output), varint(5, cache))
	}
	timer := func(sec, ns uint64) []byte { return join(varint(1, sec), varint(2, ns)) }
	chat := join(embedded(4, usage(999, 999, 999)), embedded(11, timer(6, 615500000)))
	gen := join(embedded(1, chat), embedded(2, []byte{3, 4, 5}))
	if _, err := db.ExecContext(ctx, "INSERT INTO gen_metadata VALUES(1,?)", gen); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		index, typ int
		meta       []byte
	}{
		{3, 15, join(embedded(1, timer(100, 20000)), embedded(7, timer(117, 230000)), embedded(9, usage(20, 390, 100)))},
		{4, 132, embedded(1, timer(118, 0))},
		{5, 23, embedded(1, timer(119, 0))},
		{6, 15, join(embedded(1, timer(120, 0)), embedded(8, timer(130, 0)), embedded(28, embedded(2, usage(7, 8, 70))))},
	} {
		if _, err := db.ExecContext(ctx, "INSERT INTO steps VALUES(?,?,3,?,NULL)", row.index, row.typ, row.meta); err != nil {
			t.Fatal(err)
		}
	}
	var rejected []StepSlot
	_, steps, err := ReadLocal(ctx, Summary{ID: "conversation", File: file}, 0, &rejected)
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[0].Index != 3 || steps[1].Index != 6 {
		t.Fatalf("expected only explicit and retry model calls, got %+v", steps)
	}
	if len(rejected) != 2 || rejected[0] != (StepSlot{4, 118000}) || rejected[1] != (StepSlot{5, 119000}) {
		t.Fatalf("unexpected slots eligible for ledger repair: %v", rejected)
	}
	if call := steps[0]; call.Input != 20 || call.Cached != 390 || call.Output != 100 ||
		call.TTFT == nil || *call.TTFT != 6.6155 || call.Duration == nil || math.Abs(*call.Duration-17.00021) > 1e-9 {
		t.Fatalf("generator must enrich timing without replacing step usage: %+v", call)
	}
	if steps[1].Input != 7 || steps[1].Cached != 8 || steps[1].Output != 70 {
		t.Fatalf("lost first retry's usage: %+v", steps[1])
	}
}

func TestRPCSharedGeneratorIsNotABillableStep(t *testing.T) {
	usage := jsonx.Object{"model": "gemini-4-neon", "inputTokens": 33, "cacheReadTokens": 80, "outputTokens": 100}
	generator := jsonx.Object{
		"stepIndices": []any{1, 2, 3},
		"chatModel": jsonx.Object{"timeToFirstToken": "6.6155s", "usage": jsonx.Object{"inputTokens": 999, "outputTokens": 999}},
	}
	trajectory := jsonx.Object{
		"generatorMetadata": []any{generator},
		"steps": []any{
			jsonx.Object{"type": "CORTEX_STEP_TYPE_USER_INPUT"},
			jsonx.Object{"type": "CORTEX_STEP_TYPE_PLANNER_RESPONSE", "metadata": jsonx.Object{
				"modelUsage": usage, "createdAt": "2026-11-28T00:00:00.001Z", "finishedGeneratingAt": "2026-11-28T00:00:17.002Z"}},
			jsonx.Object{"type": "CORTEX_STEP_TYPE_RUN_COMMAND", "metadata": jsonx.Object{"generatorMetadata": []any{generator}}},
			jsonx.Object{"type": "CORTEX_STEP_TYPE_ERROR_MESSAGE", "errorMessage": jsonx.Object{"error": jsonx.Object{"shortError": "timeout"}}},
		},
	}
	_, steps := FromRPC("conversation", trajectory, nil)
	if len(steps) != 1 || steps[0].Input != 33 || steps[0].Cached != 80 || steps[0].Output != 100 ||
		steps[0].TTFT == nil || *steps[0].TTFT != 6.6155 || steps[0].Anomaly == nil {
		t.Fatalf("expected one enriched model call with trailing anomaly, got %+v", steps)
	}
}
