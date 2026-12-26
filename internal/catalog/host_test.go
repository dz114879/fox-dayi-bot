package catalog

import (
	"reflect"
	"testing"
)

func TestNormalize(t *testing.T) {
	for s, want := range map[string]string{
		"https://Api.Example.COM.:8443/v1?q=value#private": "api.example.com",
		"HtTpS://user:pass@ExAMPle.com/a":                  "example.com",
		"api.example.com:80/v1":                            "api.example.com",
		"203.0.113.4:80/v1":                                "203.0.113.4",
		"2001:db8::1":                                      "2001:db8::1",
		"http://[2001:0db8::1]:8080/":                      "2001:db8::1",
		"例子.测试":                                            "xn--fsqu00a.xn--0zwm56d",
		"//another-example.com":                            "another-example.com",
	} {
		got, err := Normalize(s)
		if err != nil || got != want {
			t.Errorf("%q got %q %v want %q", s, got, err, want)
		}
	}
	for _, s := range []string{"", "intranet", "example..com", "example.com:70000", "example.com:-1", "http:///example.com", "*.example.com", "192.168.256.1", "1.2.3", "https://[example.com]/", "http://[fe80::1%25zone]", "/key/secret.com", "ftp://example.com", "two words.example", "-dash.example", "abc_123.com", "https://example.com:", "2001:db8:::55"} {
		if v, err := Normalize(s); err == nil {
			t.Errorf("%q accepted as %q", s, v)
		}
	}
}
func TestExtract(t *testing.T) {
	got := Extract([]Source{
		{"正文", "查这个：https://Api.Example.com:8111/v1/ignored.test?key=hidden.test&next=https://other.test，另一个 foo.example.org。\n```\nhttps://api.example.com\n203.0.113.5:8000\n2001:db8::ff\n```"},
		{"Embed 1", "[地址](https://api.example.com/v1) 以及 `foo.example.org`"},
		{"Embed 2", "文本 user@example.com /secret.invalid k=hidden.test [2001:db8::ff]:443"},
	})
	want := []Hit{{"2001:db8::ff", []string{"Embed 2", "正文"}}, {"203.0.113.5", []string{"正文"}}, {"api.example.com", []string{"Embed 1", "正文"}}, {"foo.example.org", []string{"Embed 1", "正文"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
func FuzzNormalize(f *testing.F) {
	for _, s := range []string{"https://x.test/v1?query", "example.com", "[2001:db8::1]:8000", "127.0.0.1", "example..net"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		host, err := Normalize(s)
		if err != nil {
			return
		}
		if again, err := Normalize(host); err != nil || again != host {
			t.Errorf("non-idempotent: %q -> %q -> %q", s, host, again)
		}
	})
}

func TestCommonPastedSettings(t *testing.T) {
	for text, want := range map[string]string{
		"Host:api.example.com":                                   "api.example.com",
		"base_url=https://api.example.com/v1":                    "api.example.com",
		"BASE_URL=api.example.com:8080/v1":                       "api.example.com",
		"https://api.example.com/v1?key=not.a.host":              "api.example.com",
		"http://u:pw@abc.test:8800/key":                          "abc.test",
		"http://[2001:db8::1]:83/api":                            "2001:db8::1",
		"secret=example.org":                                     "",
		"contact@example.org":                                    "",
		"http://127.0.0.1:9999":                                  "127.0.0.1",
		"upstream:198.51.100.2":                                  "198.51.100.2",
		"https://a.example.org/v1,https://b.example.org/v1":      "a.example.org,b.example.org",
		"https://abc.example.com?x=ftp://ignore.test":            "abc.example.com",
		"https://a.test/path;secret=ignored.net":                 "a.test",
		"https://a.example.com/one?target=https://b.example.com": "a.example.com",
	} {
		hits := Extract([]Source{{"text", text}})
		got := ""
		for _, h := range hits {
			if got != "" {
				got += ","
			}
			got += h.Host
		}
		if got != want {
			t.Errorf("for %q want %q got %q", text, want, got)
		}
	}
}
