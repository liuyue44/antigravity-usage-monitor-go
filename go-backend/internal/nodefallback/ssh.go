package nodefallback

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"usage-monitor/internal/jsonx"
	"usage-monitor/internal/paths"
)

type SSHConnection struct {
	OK bool
	BaseURL, CSRFToken, Label string
	Capabilities struct {
		Known, HasCli, HasCliPlugin, HasVsCodeExt bool
	}
}

// SSHTunnel keeps the existing Remote SSH coordinator alive only while its
// workbench exists. It never handles telemetry or receives browser requests.
type SSHTunnel struct {
	latest atomic.Pointer[SSHConnection]
	probes chan jsonx.Object
	done chan struct{}
}

func StartSSHTunnel(ctx context.Context,p paths.Paths) (*SSHTunnel,error) {
	cmd:=command(ctx,p,filepath.Join("backend","one-shot-dispatch.mjs"),"--ssh-tunnel")
	in,err:=cmd.StdinPipe()
	if err!=nil {return nil,err}
	out,err:=cmd.StdoutPipe()
	if err!=nil {_=in.Close();return nil,err}
	cmd.Stderr=os.Stderr
	cmd.Cancel=in.Close
	cmd.WaitDelay=3*time.Second
	if err=cmd.Start();err!=nil {_=in.Close();_=out.Close();return nil,err}
	t:=&SSHTunnel{probes:make(chan jsonx.Object,1),done:make(chan struct{})}
	go func(){
		defer close(t.done)
		defer cmd.Wait()
		defer in.Close()
		write,read:=json.NewEncoder(in),json.NewDecoder(out)
		for {
			select {
			case <-ctx.Done(): return
			case v:=<-t.probes:
				var next SSHConnection
				if write.Encode(v)!=nil || read.Decode(&next)!=nil {return}
				t.latest.Store(&next)
			}
		}
	}()
	return t,nil
}

func (t *SSHTunnel) Probe(authority string, origins []string, capabilities bool) {
	select {
	case t.probes<-jsonx.Object{"authority":authority,"origins":origins,"requireCapabilities":capabilities}:
	default:
	}
}

func (t *SSHTunnel) Latest() (*SSHConnection, bool) {
	select {
	case <-t.done: return nil,false
	default: return t.latest.Load(),true
	}
}
