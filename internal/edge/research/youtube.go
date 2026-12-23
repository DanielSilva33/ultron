package research

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// YouTube shows its pages to people only, and gives anyone the title and the
// channel of a video through oEmbed. So its links are checked there, and the
// file says so.
const (
	oembedURL   = "https://www.youtube.com/oembed"
	oembedMost  = 64 << 10
	watchURL    = "https://www.youtube.com/watch?v="
	playlistURL = "https://www.youtube.com/playlist?list="
)

var (
	videoRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	})
	playlistRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[A-Za-z0-9_-]{12,64}$`)
	})
)

// youtube is the one spelling of a video's or a playlist's address, without
// what a share button or a player adds. ok is false for any other page.
func youtube(u *url.URL) (canonical string, ok bool) {
	q, path := u.Query(), strings.TrimRight(u.Path, "/")
	video := ""
	switch strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") {
	case "youtu.be":
		video = strings.TrimPrefix(path, "/")
	case "youtube.com", "www.youtube.com", "m.youtube.com":
		switch path {
		case "/watch":
			video = q.Get("v")
		case "/playlist":
			if id := q.Get("list"); playlistRE().MatchString(id) {
				return playlistURL + id, true
			}
		}
	}
	if !videoRE().MatchString(video) {
		return "", false
	}
	return watchURL + video, true
}

// oembed fills l from YouTube's answer about l.URL, a canonical address.
func oembed(ctx context.Context, client *http.Client, l *Checked) error {
	// A redirect here is the robot check, or an answer from another host.
	fixed := *client
	fixed.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := get(ctx, &fixed, oembedURL+"?"+url.Values{"format": {"json"}, "url": {l.URL}}.Encode(), "application/json", l)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest, http.StatusNotFound:
		return refusal("YouTube has no such video or playlist")
	case http.StatusUnauthorized, http.StatusForbidden:
		return refusal("the video is private, or its owner does not let other sites show it")
	default:
		return refusal(fmt.Sprintf("not opened: YouTube answered %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, oembedMost))
	if err != nil {
		return err
	}
	var v struct {
		Title  string `json:"title"`
		Author string `json:"author_name"`
	}
	if json.Unmarshal(body, &v) != nil {
		return refusal("not opened: YouTube's answer does not read")
	}
	if l.PageTitle = plain(v.Title, titleMost); l.PageTitle == "" {
		return refusal("YouTube gives the video no title")
	}
	l.CheckedBy, l.FinalURL = ByOEmbed, l.URL
	l.TitleCheck = titleCheck(l.Title, l.PageTitle, "www.youtube.com")
	if l.PageAuthor = plain(v.Author, authorMost); l.PageAuthor != "" {
		l.AuthorChecked, l.AuthorDiffers = true, !sameAuthor(l.Author, l.PageAuthor)
	}
	return nil
}

// sameAuthor takes a channel's name inside a longer claim, and the reverse.
func sameAuthor(claim, page string) bool {
	c, p := words(claim), words(page)
	if len(c) == 0 || len(p) == 0 {
		return false
	}
	return hasRun(c, p) || hasRun(p, c) || alike(c, p) >= 0.6
}
