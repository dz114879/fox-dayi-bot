package main

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestTestJournalLabels(t *testing.T) {
	for id, want := range map[string]string{
		"fox:private:status:1":  "按钮 系统环境",
		"fox:private:refresh:0": "按钮 刷新",
		"fox:private:secret:2":  "其他按钮",
		"fox:private:status:X":  "其他按钮",
	} {
		if got := testButton(id); got != want {
			t.Fatalf("unexpected button label %q", got)
		}
	}
	raw := []byte(`{"id":"803","type":2,"application_id":"99","token":"dummy","version":1,"user":{"id":"1"},"data":{"type":1,"name":"api速查表","id":"700","options":[{"type":1,"name":"查询","options":[{"type":3,"name":"地址","value":"private.example.org"}]}]}}`)
	i, err := discord.UnmarshalInteraction(raw)
	if err != nil || testAction(i) != "/api速查表 查询" {
		t.Fatal("expected a fixed subcommand label without its argument")
	}
}
