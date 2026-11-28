package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMCPMixedFramingAndNotifications(t *testing.T) {
	init:=`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	line:=`{"jsonrpc":"2.0","id":"test","method":"tools/list"}`
	ping:=`{"jsonrpc":"2.0","id":3,"method":"ping"}`
	notify:=`{"jsonrpc":"2.0","method":"notifications/initialized"}`
	input:=fmt.Sprintf("Content-Length: %d\r\nContent-Type: application/json\r\n\r\n%s%s\n%s\nContent-Length: %d\r\n\r\n%s",
		len(init),init,notify,line,len(ping),ping)
	var buf bytes.Buffer
	if err:=Serve(strings.NewReader(input),&buf,"1.5.6");err!=nil {t.Fatal(err)}
	reader:=bufio.NewReader(&buf)
	for i,lsp:=range []bool{true,false,true} {
		raw,framed,err:=frame(reader)
		if err!=nil || framed!=lsp {t.Fatalf("response %d framed=%v err=%v",i,framed,err)}
		var msg struct{Result map[string]json.RawMessage}
		if err=json.Unmarshal(raw,&msg);err!=nil {t.Fatal(err)}
		switch i {
		case 0:if string(msg.Result["protocolVersion"])!=`"2025-11-25"` {t.Fatalf("initialize: %s",raw)}
		case 1:if string(msg.Result["tools"])!="[]" {t.Fatalf("tools/list: %s",raw)}
		case 2:if len(msg.Result)!=0 {t.Fatalf("ping: %s",raw)}
		}
	}
	if reader.Buffered()!=0 || buf.Len()!=0 {t.Fatal("extra response to notification")}
}
