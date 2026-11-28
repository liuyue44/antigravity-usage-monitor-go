//go:build !windows

package nodefallback

import "os/exec"

func hide(*exec.Cmd) {}
