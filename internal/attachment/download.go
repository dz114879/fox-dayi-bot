// Package attachment accepts only resolved Discord CDN file attachments.
// A message body, embed URL, proxy URL or recognized host is never a source.
package attachment

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
)

type Fetch func(context.Context, discord.Attachment, int) ([]byte, error)

var (
	ErrSource   = errors.New("附件来源无效")
	ErrLimit    = errors.New("附件超过大小限制")
	ErrDownload = errors.New("附件下载失败")
)
var path = regexp.MustCompile(`^/(?:ephemeral-)?attachments/[1-9][0-9]*/([1-9][0-9]*)/[^/]+$`)

func New(transport http.RoundTripper) Fetch {
	client := &http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, a discord.Attachment, limit int) ([]byte, error) {
		if a.Size < 0 || limit < 1 || a.Size > limit {
			return nil, ErrLimit
		}
		u, err := url.Parse(a.URL)
		if err != nil || u.Scheme != "https" || u.Host != "cdn.discordapp.com" || u.User != nil || u.Fragment != "" || strings.ContainsAny(u.Path, "\\\x00\r\n") {
			return nil, ErrSource
		}
		m := path.FindStringSubmatch(u.Path)
		if m == nil || a.ID == 0 || a.ID.String() != m[1] || strings.HasSuffix(u.Path, "/.") || strings.HasSuffix(u.Path, "/..") {
			return nil, ErrSource
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, ErrSource
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, ErrDownload
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, ErrDownload
		}
		if resp.ContentLength > int64(limit) {
			return nil, ErrLimit
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
		if err != nil || len(data) == 0 {
			return nil, ErrDownload
		}
		if len(data) > limit {
			return nil, ErrLimit
		}
		return data, nil
	}
}
