package research

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	dayMinutes = 24 * 60
	daySeconds = dayMinutes * 60
	videosMost = 5000
)

// Minutes is a length the session claims. What is no length reads as 0, not
// known: a slip in it must not refuse an answer full of good links.
type Minutes int

func (m *Minutes) UnmarshalJSON(b []byte) error {
	var f float64
	*m = 0
	if json.Unmarshal(b, &f) == nil && f >= 1 && f <= dayMinutes {
		*m = Minutes(math.Round(f))
	}
	return nil
}

// minutes rounds to the nearest one, and up to 1.
func minutes(seconds int) int { return max(1, (seconds+30)/60) }

var (
	countRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(\d{1,4}|\d,\d{3})$`)
	})
	clockRE = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:(\d{1,2}):)?(\d{1,2}):(\d{2})$`)
	})
)

// seconds reads 7:58 or 1:02:03; 0 is no length.
func seconds(clock string) int {
	m := clockRE().FindStringSubmatch(clock)
	if m == nil {
		return 0
	}
	h, _ := strconv.Atoi(m[1])
	mins, _ := strconv.Atoi(m[2])
	s, _ := strconv.Atoi(m[3])
	if s > 59 || m[1] != "" && mins > 59 {
		return 0
	}
	if n := h*3600 + mins*60 + s; n <= daySeconds {
		return n
	}
	return 0
}

// playlistDataRE finds what stands before the JSON a playlist's page is drawn
// from. With its script tag: a title may hold the words, but no tag.
var playlistDataRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`<script[^<>]*>var ytInitialData = `) })

// playlistPage is what is read of that JSON.
type playlistPage struct {
	Header struct {
		List struct {
			Count struct {
				Runs []struct{ Text string }
			} `json:"numVideosText"`
		} `json:"playlistHeaderRenderer"`
	}
	Contents struct {
		Columns struct {
			Tabs []struct {
				Tab struct {
					Content struct {
						List struct {
							Contents []struct {
								Section struct {
									Contents []struct {
										Video *playlistVideo `json:"lockupViewModel"`
									}
								} `json:"itemSectionRenderer"`
							}
						} `json:"sectionListRenderer"`
					}
				} `json:"tabRenderer"`
			}
		} `json:"twoColumnBrowseResultsRenderer"`
	}
}

type playlistVideo struct {
	ID    string `json:"contentId"`
	Image struct {
		Thumbnail struct {
			Overlays []struct {
				Bottom struct {
					Badges []struct {
						Badge struct{ Text string } `json:"thumbnailBadgeViewModel"`
					}
				} `json:"thumbnailBottomOverlayViewModel"`
			}
		} `json:"thumbnailViewModel"`
	} `json:"contentImage"`
}

func (v playlistVideo) seconds() int {
	for _, o := range v.Image.Thumbnail.Overlays {
		for _, b := range o.Bottom.Badges {
			if n := seconds(b.Badge.Text); n > 0 {
				return n
			}
		}
	}
	return 0
}

// readPlaylist gives how many videos a playlist has, the seconds of each one
// its page shows, and their sum when the page shows them all: a long list may
// show only its first ones. 0 is not known. Only numbers and video ids leave it.
func readPlaylist(body []byte) (videos, total int, each map[string]int) {
	at := playlistDataRE().FindIndex(body)
	var p playlistPage
	if at == nil || json.NewDecoder(bytes.NewReader(body[at[1]:])).Decode(&p) != nil {
		return 0, 0, nil
	}
	if runs := p.Header.List.Count.Runs; len(runs) > 0 && countRE().MatchString(runs[0].Text) {
		if n, _ := strconv.Atoi(strings.ReplaceAll(runs[0].Text, ",", "")); n <= videosMost {
			videos = n
		}
	}
	each = map[string]int{}
	read := 0
	for _, tab := range p.Contents.Columns.Tabs {
		for _, part := range tab.Tab.Content.List.Contents {
			for _, c := range part.Section.Contents {
				if c.Video == nil || !videoRE().MatchString(c.Video.ID) {
					continue
				}
				if n := c.Video.seconds(); n > 0 {
					each[c.Video.ID] = n
					total += n
					read++
				}
			}
		}
	}
	if read != videos {
		total = 0
	}
	return videos, total, each
}

// lengths opens the page of a playlist oembed took, fills l and gives the
// seconds of its videos. A page that does not read costs the length, never
// the link. A video's own page is not asked: to a client that is no browser
// it answers with a robot check, and the player with an error (2026-12-22).
func lengths(ctx context.Context, client *http.Client, l *Checked) map[string]int {
	if l.CheckedBy != ByOEmbed || !strings.HasPrefix(l.URL, playlistURL) {
		return nil
	}
	fixed := *client
	fixed.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// In English, for the form of its numbers. Its status is not the link's.
	resp, err := get(ctx, &fixed, l.URL, "text/html", &Checked{Link: Link{Language: "en"}})
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, pageMost))
	if err != nil {
		return nil
	}
	videos, total, each := readPlaylist(body)
	l.PageVideos = videos
	if total > 0 {
		l.MinutesChecked, l.PageMinutes = true, minutes(total)
	}
	return each
}

// fromPlaylist gives a video the length a playlist of the same list shows.
func (l *Checked) fromPlaylist(each map[string]int) {
	id, ok := strings.CutPrefix(l.URL, watchURL)
	if n := each[id]; ok && l.CheckedBy == ByOEmbed && n > 0 {
		l.MinutesChecked, l.PageMinutes = true, minutes(n)
	}
}
