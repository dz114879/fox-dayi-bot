//go:build !linux

package ocr

import "os/exec"

func peak(*exec.Cmd) int64 { return 0 }
