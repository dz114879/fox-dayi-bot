package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fox-dayi-bot/internal/catalog"
)

func TestStageAndVerification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backup # ?.db")
	ctx := t.Context()
	var out bytes.Buffer
	good := `{"host":"https://x.example:9001/private?key=hidden","verdict":"good","name":"示例"}`
	bad := `{"host":"x.example","verdict":"bad","name":"冲突"}`
	if err := stage(ctx, path, strings.NewReader("["+good+","+bad+"]"), &out); err == nil || strings.Contains(out.String(), "hidden") {
		t.Fatal("sensitive report or conflict accepted")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("conflict wrote DB")
	}
	out.Reset()
	if err := stage(ctx, path, strings.NewReader("["+good+"]"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "hidden") {
		t.Fatal("report emitted raw URI")
	}
	if err := stage(ctx, path, strings.NewReader("[]"), &out); err == nil {
		t.Fatal("overwrote DB")
	}
	s, err := catalog.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 104 {
		_, err = tx.Exec(`INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,serial,created_ms,updated_ms,source)
   VALUES('55','0','0','0','0','legacy','','custom','[]','active',1,?,?,?,'legacy.sync')`, i+1, i+1, i+1)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	s.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err = verifyStage(ctx, path, &out); err != nil {
		t.Fatal(err)
	}
	var report auditStage
	if err = json.Unmarshal(out.Bytes(), &report); err != nil || report.Counts["55"] != 104 || len(report.Cases) != 104 || report.Good != 1 || report.Cases[0].Serial != 104 {
		t.Fatal(report.Counts, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("verification touched backup")
	}
}
