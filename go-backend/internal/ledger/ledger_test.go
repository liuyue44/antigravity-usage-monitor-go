package ledger

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"usage-monitor/internal/jsonx"
)

func TestLedgerRoundTripWithNodeTuple(t *testing.T) {
	ctx:=context.Background()
	l,err:=Open(ctx,filepath.Join(t.TempDir(),"trajectory_store.sqlite"))
	if err!=nil {t.Fatal(err)}
	t.Cleanup(func(){_ = l.Close()})
	_,err=l.db.ExecContext(ctx,"INSERT INTO conversations(cascade_id,lower_id,step_count,write_seq,updated_at_ms,meta_json) VALUES(?,?,?,?,?,?)",
		"Case-ID","case-id",1,0,1000,`{"title":"original","extra":{"keep":true}}`)
	if err!=nil {t.Fatal(err)}
	_,err=l.db.ExecContext(ctx,"INSERT INTO steps(cascade_id,pos,accounting_json,detail_json) VALUES(?,?,?,?)",
		"Case-ID",0,`[4,1000,12,"gemini", "", "", "", "",1,100,200,80,20,60,2,40,0.5,null,4,"some-account",null]`,
		`{"turnPrompt":"kept","contextTokens":300}`)
	if err!=nil {t.Fatal(err)}
	steps,err:=l.Steps(ctx,"case-id")
	if err!=nil || len(steps)!=1 {t.Fatalf("steps=%v err=%v",steps,err)}
	if s:=steps[0]; s.Cached!=200 || s.TPS==nil || *s.TPS!=40 || s.Detail["turnPrompt"]!="kept" || s.Account!="some-account" {
		t.Fatalf("bad tuple decode: %+v",s)
	}
	err=l.Put(ctx,Summary{ID:"case-id",Title:"updated",Signature:"local-source"},
		[]Step{{Index:7,Created:2000,Flags:Complete,Input:10,Cached:20,Output:30,Response:30,Detail:jsonx.Object{"turnIndex":2}}})
	if err!=nil {t.Fatal(err)}
	steps,err=l.Steps(ctx,"CASE-ID")
	if err!=nil || len(steps)!=2 || steps[0].Detail["turnPrompt"]!="kept" || steps[1].Index!=7 || steps[1].Response!=30 {
		t.Fatalf("steps=%v err=%v",steps,err)
	}
	var raw string
	if err=l.db.QueryRowContext(ctx,"SELECT accounting_json FROM steps WHERE cascade_id='Case-ID' AND pos=1").Scan(&raw);err!=nil {t.Fatal(err)}
	var tuple []any
	if json.Unmarshal([]byte(raw),&tuple)!=nil || len(tuple)!=21 || jsonx.Int(tuple[9])!=10 {t.Fatalf("non-Node tuple: %s",raw)}
	c,err:=l.Summaries(ctx)
	if err!=nil || len(c)!=1 || c[0].Count!=2 || c[0].Seq!=1 || c[0].Title!="updated" {
		t.Fatalf("summaries=%+v revision=%d err=%v",c,l.Revision(ctx),err)
	}
}

func TestRepairOldGoSourceRetainsHistory(t *testing.T) {
	ctx := context.Background()
	l, err := Open(ctx, filepath.Join(t.TempDir(), "trajectory_store.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c := Summary{ID: "conversation", Signature: "old-go-signature"}
	initial := []Step{
		{Index: 3, Created: 1000, Output: 100},
		{Index: 4, Created: 2000, Output: 100}, // Duplicate usage from a tool row.
		{Index: 5, Created: 3000, Output: 50, Flags: Reverted},
		{Index: 8, Created: 4000, Output: 60}, // A slot no longer present in the source.
	}
	if err := l.Put(ctx, c, initial); err != nil {
		t.Fatal(err)
	}
	c.Signature = StepSourceVersion + "current-source"
	current := []Step{initial[0], {Index: 9, Created: 5000, Output: 80}}
	rejected := []StepSlot{{4, 2000}, {5, 3000}}
	if _, err := l.PutSource(ctx, &c, current, rejected, false); err != nil {
		t.Fatal(err)
	}
	var order []int
	err = l.WalkTailDetails(ctx, c.ID, 1, func(_ string, s Step) {
		order = append(order, s.Index)
		if (s.Detail != nil) != (s.Index == 9) {
			t.Errorf("noncontiguous ledger positions: step %d detail=%v", s.Index, s.Detail)
		}
	})
	if err != nil || len(order) != 4 || order[0] != 3 || order[1] != 5 || order[2] != 8 || order[3] != 9 {
		t.Fatalf("expected only the bad row to be removed: order=%v err=%v", order, err)
	}
	summaries, err := l.Summaries(ctx)
	if err != nil || len(summaries) != 1 || summaries[0].Count != 4 || summaries[0].Signature != c.Signature {
		t.Fatalf("bad repaired summary: %+v err=%v", summaries, err)
	}
}
