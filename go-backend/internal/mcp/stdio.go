// Package mcp implements the zero-tool MCP host's stdio framing and JSON-RPC API.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const maxFrame=4<<20

func line(in *bufio.Reader,max int) ([]byte,error) {
	var buf []byte
	for {
		b,err:=in.ReadSlice('\n')
		if len(buf)+len(b)>max {return nil,errors.New("MCP input exceeds frame limit")}
		if err==nil {if buf==nil {return b,nil};return append(buf,b...),nil}
		buf=append(buf,b...)
		if errors.Is(err,bufio.ErrBufferFull) {continue}
		if err==io.EOF && len(buf)>0 {return buf,nil}
		return nil,err
	}
}

func frame(in *bufio.Reader) ([]byte,bool,error) {
	for {
		raw,err:=line(in,maxFrame)
		if err!=nil {return nil,false,err}
		raw=bytes.TrimSpace(bytes.TrimPrefix(raw,[]byte{239,187,191}))
		if len(raw)==0 {continue}
		h:=strings.ToLower(string(raw[:min(16,len(raw))]))
		if !strings.HasPrefix(h,"content-length:") && !strings.HasPrefix(h,"content-type:") {return raw,false,nil}
		size:=-1
		budget:=8192
		for len(raw)>0 {
			budget-=len(raw)
			if budget<=0 {return nil,true,errors.New("MCP headers exceed limit")}
			name,value,ok:=strings.Cut(string(raw),":")
			if !ok {return nil,true,errors.New("invalid MCP header")}
			if strings.EqualFold(name,"Content-Length") {
				n,e:=strconv.Atoi(strings.TrimSpace(value))
				if e!=nil || n<=0 || n>maxFrame || size>=0 {return nil,true,errors.New("invalid MCP Content-Length")}
				size=n
			}
			raw,err=line(in,budget)
			if err!=nil {if err==io.EOF {err=io.ErrUnexpectedEOF};return nil,true,err}
			raw=bytes.TrimSpace(raw)
		}
		if size<0 {return nil,true,errors.New("missing MCP Content-Length")}
		b:=make([]byte,size);_,err=io.ReadFull(in,b)
		if err==io.EOF {err=io.ErrUnexpectedEOF}
		return b,true,err
	}
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID json.RawMessage `json:"id"`
	Method string `json:"method"`
	Params struct {ProtocolVersion string `json:"protocolVersion"`} `json:"params"`
}
type rpcError struct {Code int `json:"code"`;Message string `json:"message"`}
type rpcResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID json.RawMessage `json:"id"`
	Result any `json:"result,omitempty"`
	Error *rpcError `json:"error,omitempty"`
}

func handle(raw []byte,version string) *rpcResponse {
	var req rpcRequest
	out:=&rpcResponse{JSONRPC:"2.0",ID:json.RawMessage("null")}
	if !json.Valid(raw) {out.Error=&rpcError{-32700,"Parse error"};return out}
	if json.Unmarshal(raw,&req)!=nil || req.JSONRPC!="2.0" || req.Method=="" {
		out.Error=&rpcError{-32600,"Invalid Request"};return out
	}
	if req.ID==nil {return nil}
	if req.ID[0]!='n' && req.ID[0]!='"' && req.ID[0]!='-' && (req.ID[0]<'0' || req.ID[0]>'9') {
		out.Error=&rpcError{-32600,"Invalid Request"};return out
	}
	out.ID=req.ID
	switch req.Method {
	case "initialize":
		p:=strings.TrimSpace(req.Params.ProtocolVersion)
		switch p {case "2025-11-25","2025-06-18","2025-03-26","2024-11-05":default:p="2025-03-26"}
		out.Result=map[string]any{"protocolVersion":p,"capabilities":map[string]any{"tools":struct{}{}},
			"serverInfo":map[string]string{"name":"usage-monitor-host","version":version}}
	case "ping":out.Result=struct{}{}
	case "tools/list":out.Result=map[string][]any{"tools":{}}
	case "resources/list":out.Result=map[string][]any{"resources":{}}
	case "resources/templates/list":out.Result=map[string][]any{"resourceTemplates":{}}
	case "prompts/list":out.Result=map[string][]any{"prompts":{}}
	default:out.Error=&rpcError{-32601,"Method not found: "+req.Method}
	}
	return out
}

func Serve(input io.Reader,output io.Writer,version string) error {
	in:=bufio.NewReaderSize(input,8192)
	for {
		raw,lsp,err:=frame(in)
		if err!=nil {if err==io.EOF {return nil};return err}
		v:=handle(raw,version)
		if v==nil {continue}
		b,err:=json.Marshal(v)
		if err!=nil {return err}
		if lsp {
			if _,err=fmt.Fprintf(output,"Content-Length: %d\r\n\r\n",len(b));err!=nil {return err}
		} else {b=append(b,'\n')}
		if _,err=output.Write(b);err!=nil {return err}
	}
}
