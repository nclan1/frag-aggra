package main

import (
	"context"
	"errors"
	"frag-aggra/internal/models"
	"frag-aggra/internal/scraper"
	"reflect"
	"testing"
	"time"

	"github.com/vartanbeno/go-reddit/v2/reddit"
)

type backfillTestSource struct {
	scraper.RedditScraper
	fetch func(string, int, string) ([]*scraper.RedditPost, error)
}

func (s backfillTestSource) FetchPaginatedPosts(_ context.Context, subreddit string, limit int, after string) ([]*scraper.RedditPost, error) {
	return s.fetch(subreddit, limit, after)
}

func TestBackfillLimits(t *testing.T) {
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	post := func(id, title, body string, created time.Time) *scraper.RedditPost {
		return &scraper.RedditPost{Post: reddit.Post{
			ID: id, FullID: "t3_" + id, Title: title, Body: body,
			Created:   &reddit.Timestamp{Time: created},
			Permalink: "/comments/" + id, Author: "seller",
		}, AuthorFlairText: "Legacy:4/Buys:2/Sales:17"}
	}
	posts := []*scraper.RedditPost{
		post("wanted", "[WTB] Bottle", "Buying", cutoff.Add(time.Hour)),
		post("new", "[wts] Bottle", "50ml $60", cutoff.Add(time.Second)),
		post("boundary", "Decants", "[WTS] 5ml $15", cutoff),
		post("old", "[WTS] Old listing", "10ml $20", cutoff.Add(-time.Second)),
		post("older", "[WTS] Older listing", "20ml $30", cutoff.Add(-time.Hour)),
	}
	for _, tt := range []struct {
		name     string
		source   string
		maxPosts int
		cutoff   time.Time
		pages    [][]*scraper.RedditPost
		wantIDs  []string
	}{
		{"count within page", "fragranceswap", 1, cutoff, [][]*scraper.RedditPost{posts}, []string{"new"}},
		{"count across pages", "decantswap", 2, cutoff, [][]*scraper.RedditPost{posts[:2], posts[2:]}, []string{"new", "boundary"}},
		{"inclusive age cutoff", "decantswap", 4, cutoff, [][]*scraper.RedditPost{posts}, []string{"new", "boundary"}},
		{"disabled age cutoff", "fragranceswap", 3, time.Time{}, [][]*scraper.RedditPost{posts}, []string{"new", "boundary", "old"}},
		{"source exhausted", "decantswap", 4, time.Time{}, [][]*scraper.RedditPost{posts[:2], {}}, []string{"new"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page := 0
			source := &backfillTestSource{fetch: func(subreddit string, limit int, after string) ([]*scraper.RedditPost, error) {
				if subreddit != tt.source || limit != 5 {
					t.Fatalf("wrong request: subreddit=%q limit=%d", subreddit, limit)
				}
				if page >= len(tt.pages) {
					t.Fatal("fetched beyond configured limit or source exhaustion")
				}
				wantAfter := ""
				if page > 0 {
					previous := tt.pages[page-1]
					wantAfter = previous[len(previous)-1].FullID
				}
				if after != wantAfter {
					t.Fatalf("after=%q, want %q", after, wantAfter)
				}
				result := tt.pages[page]
				page++
				return result, nil
			}}
			var gotIDs []string
			count, err := backfill(context.Background(), source, tt.source, 5, tt.maxPosts, tt.cutoff, func(job models.Post) error {
				gotIDs = append(gotIDs, job.PostID)
				if job.Subreddit != tt.source || job.SellerUsername != "seller" || job.URL != "https://www.reddit.com/comments/"+job.PostID {
					t.Errorf("lost job metadata: %+v", job)
				}
				if job.SellerSales == nil || *job.SellerSales != 17 || job.SellerBuys == nil || *job.SellerBuys != 2 || job.SellerLegacy == nil || *job.SellerLegacy != 4 || job.SellerFlair != "Legacy:4/Buys:2/Sales:17" {
					t.Errorf("lost seller flair: %+v", job)
				}
				return nil
			})
			if err != nil || count != len(tt.wantIDs) || !reflect.DeepEqual(gotIDs, tt.wantIDs) {
				t.Fatalf("queued=%v count=%d err=%v; want %v", gotIDs, count, err, tt.wantIDs)
			}
		})
	}
}

func TestBackfillReportsPartialFailure(t *testing.T) {
	failure := errors.New("service unavailable")
	for _, failFetch := range []bool{false, true} {
		t.Run(map[bool]string{false: "publish", true: "fetch"}[failFetch], func(t *testing.T) {
			source := &backfillTestSource{fetch: func(string, int, string) ([]*scraper.RedditPost, error) {
				if failFetch {
					return nil, failure
				}
				return []*scraper.RedditPost{{Post: reddit.Post{ID: "one", Title: "[WTS] One"}}, {Post: reddit.Post{ID: "two", Title: "[WTS] Two"}}}, nil
			}}
			var ids []string
			count, err := backfill(context.Background(), source, "decantswap", 5, 3, time.Time{}, func(job models.Post) error {
				if job.PostID == "two" {
					return failure
				}
				ids = append(ids, job.PostID)
				return nil
			})
			want := 1
			if failFetch {
				want = 0
			}
			if !errors.Is(err, failure) || count != want || len(ids) != want {
				t.Fatalf("count=%d queued=%v err=%v; want count=%d and service failure", count, ids, err, want)
			}
		})
	}
}
