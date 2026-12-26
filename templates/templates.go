// Package templates loads the operational copies on startup. Embedded examples
// keep the isolated rehearsal self-contained.
package templates

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"text/template"
)

//go:embed *.txt
var examples embed.FS

type Set struct {
	direct map[string]*template.Template
	public map[string]string
}
type Fields struct{ Target, Actor, Reason, Time, Impact string }

func Load(dir string) (*Set, error) {
	var root fs.FS = examples
	if dir != "" {
		root = os.DirFS(dir)
	}
	t := &Set{direct: map[string]*template.Template{}, public: map[string]string{}}
	// Printable values survive quoted output. Comments and unused branches do not emit them.
	sample := Fields{"foxCheck_Target", "foxCheck_Actor", "foxCheck_Reason", "foxCheck_Time", "foxCheck_Impact"}
	for _, k := range []string{"third", "cloud", "flush", "custom"} {
		name := "dm-" + k + ".txt"
		raw, err := fs.ReadFile(root, name)
		if err != nil || len(raw) > 32768 || len(bytes.TrimSpace(raw)) == 0 {
			return nil, fmt.Errorf("请检查私信模板 %s", name)
		}
		temp, err := template.New(k).Option("missingkey=error").Parse(string(raw))
		if err != nil {
			return nil, fmt.Errorf("模板 %s 格式错误", name)
		}
		t.direct[k] = temp
		rendered, err := t.Render(k, sample)
		if err != nil {
			return nil, fmt.Errorf("模板 %s 无法渲染", name)
		}
		for _, marker := range []string{sample.Target, sample.Actor, sample.Reason, sample.Time, sample.Impact} {
			if !strings.Contains(rendered, marker) {
				return nil, fmt.Errorf("模板 %s 缺少 %s", name, strings.TrimPrefix(marker, "foxCheck_"))
			}
		}
		if k != "custom" {
			public, err := fs.ReadFile(root, "public-"+k+".txt")
			if err == nil {
				t.public[k] = strings.TrimSpace(string(public))
			} else if !os.IsNotExist(err) {
				return nil, fmt.Errorf("公开说明 %s 读取失败", k)
			}
		}
	}
	return t, nil
}
func (t *Set) Render(key string, f Fields) (string, error) {
	temp := t.direct[key]
	if temp == nil {
		return "", fmt.Errorf("找不到对应的私信模板")
	}
	var buf bytes.Buffer
	if err := temp.Execute(&buf, f); err != nil {
		return "", err
	}
	return buf.String(), nil
}
func (t *Set) Explanation(k string) string { return t.public[k] }
