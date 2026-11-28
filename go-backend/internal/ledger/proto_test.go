package ledger

import (
	"encoding/binary"
	"errors"
	"testing"
)

func varint(field int,v uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(nil,uint64(field<<3)),v)
}

func embedded(field int,data []byte) []byte {
	b:=binary.AppendUvarint(nil,uint64(field<<3|2))
	return append(binary.AppendUvarint(b,uint64(len(data))),data...)
}

func join(parts ...[]byte) []byte {
	var b []byte
	for _,p:=range parts {b=append(b,p...)}
	return b
}

func TestGeneratorWireUsageAndTiming(t *testing.T) {
	usage:=join(varint(1,1667),varint(2,140),varint(3,70),varint(5,320),varint(9,20),varint(10,50))
	chat:=join(embedded(4,usage),embedded(11,join(varint(1,2),varint(2,250000000))),
		embedded(19,[]byte("gemini-pro")),embedded(20,join(embedded(1,[]byte("parent_cascade_id")),embedded(2,[]byte("parent")))))
	g,err:=decodeGenerator(join(varint(2,4),embedded(1,chat),embedded(2,[]byte{9,10})),false)
	if err!=nil {t.Fatal(err)}
	if g.Model!="MODEL_PLACEHOLDER_M667" || g.ResponseModel!="gemini-pro" || g.Input!=140 || g.Cached!=320 || g.Thinking!=20 ||
		g.Response!=50 || g.TTFT==nil || *g.TTFT!=2.25 || g.parent!="parent" || len(g.indices)!=3 || g.indices[2]!=10 {
		t.Fatalf("bad generator decode: %+v",g)
	}
	s:=g.Step;s.Created,s.Flags=1000,Complete
	Timing(&s,5000)
	if s.TPS==nil || *s.TPS!=17.5 || !s.Has(SpeedEligible) {t.Fatalf("bad timing: %+v",s)}
}

func TestWireRejectsTruncatedValues(t *testing.T) {
	for _,b:=range [][]byte{{0},{0x80},{0x0a,3,49},{0x09,0},{0x0d,0,0}} {
		if !errors.Is(wire(b,func(wireField){}),errWire) {t.Errorf("accepted %x",b)}
	}
}
