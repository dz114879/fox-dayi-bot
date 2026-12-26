//go:build !linux

package ops

import "time"

func cpu(time.Duration) string { return Unknown }
func disk(string) string       { return Unknown }
