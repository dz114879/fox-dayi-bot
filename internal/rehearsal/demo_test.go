package rehearsal

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestDemo(t *testing.T) {
	path := t.TempDir()
	t.Setenv("TMPDIR", path)
	var out bytes.Buffer
	if err := Run(t.Context(), &out); err != nil {
		t.Fatal(err, out.String())
	}
	if !strings.Contains(out.String(), "6/6  对账通过") || !strings.Contains(out.String(), "故障复核 6/6") {
		t.Fatal(out.String())
	}
	if files, err := os.ReadDir(path); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
