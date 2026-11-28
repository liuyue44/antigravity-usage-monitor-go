package statusline

import (
	"strings"
	"testing"
	"time"
)

func TestCapsuleFormatting(t *testing.T) {
	c:=capsule{has:true,running:true,roots:2,subs:1,steps:5,tps:82.5,ttft:.42,used:37}
	o:=options{slots:[]string{"tps","ttft","context"},language:"en-US",multi:true}
	want:="● 2 active · 1 sub   82.5 t/s | 0.42s | Ctx 37%"
	if got:=format(c,o);got!=want {t.Fatalf("got %q want %q",got,want)}
	o.color=true
	got:=format(c,o)
	if !strings.Contains(got,"\x1b[38;2;52;211;153m") || !strings.Contains(got,"\x1b[48;2;36;72;128m") {
		t.Fatalf("capsule lacks expected 24-bit colors: %q",got)
	}
	if strings.ContainsAny(got,"\r\n") {t.Fatalf("multi-line capsule: %q",got)}
	o.model="Gemini Test (High)"
	o.mode="plan"
	val:=jsonValue(c,o,time.Unix(0,0))
	if m:=val["model"].(obj);m["displayName"]!="Gemini Test" || m["effort"]!="high" || m["cycleMode"]!="plan" {
		t.Fatalf("model fields: %v",m)
	}
}
