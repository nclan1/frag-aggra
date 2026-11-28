package scraper

import (
	"context"
	"encoding/json"
	"fmt"
	"frag-aggra/internal/models"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/vartanbeno/go-reddit/v2/reddit"
)

func TestSalePostsRetainSourceAndPermalink(t *testing.T) {
	for _, source := range []string{"fragranceswap", "decantswap"} {
		t.Run(source, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/r/"+source+"/") {
					t.Errorf("requested wrong community: %s", r.URL.Path)
				}
				if strings.Contains(r.URL.Path, "search") && (r.URL.Query().Get("restrict_sr") != "true" || r.URL.Query().Get("q") != "oud wood") {
					t.Errorf("search was not restricted: %s", r.URL.RawQuery)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"kind":"Listing","data":{"children":[
					{"kind":"t3","data":{"id":"sale","title":"[wts] Oud Wood","selftext":"10ml $25","author":"seller","url":"https://imgur.com/not-the-post","permalink":"/r/%s/comments/sale/oud_wood/"}},
					{"kind":"t3","data":{"id":"wanted","title":"[WTB] Oud Wood","selftext":"Buying","author":"buyer"}}
				]}}`, source)
			}))
			defer server.Close()
			client, err := reddit.NewReadonlyClient()
			if err != nil {
				t.Fatal(err)
			}
			client.BaseURL, _ = url.Parse(server.URL + "/")
			sc := &RedditScraper{client: client}
			for _, fetch := range []func() ([]models.Post, error){
				func() ([]models.Post, error) { return sc.FetchPost(source, 25) },
				func() ([]models.Post, error) { return sc.SearchPosts(context.Background(), source, "oud wood", 25) },
			} {
				posts, err := fetch()
				if err != nil {
					t.Fatal(err)
				}
				if len(posts) != 1 {
					t.Fatalf("got %d sale posts, want 1", len(posts))
				}
				post := posts[0]
				if post.Subreddit != source || post.URL != "https://www.reddit.com/r/"+source+"/comments/sale/oud_wood/" || post.SellerUsername != "seller" || post.Body != "10ml $25" {
					t.Fatalf("lost source or post details: %+v", post)
				}
			}
		})
	}
}

func TestSellerFlairSurvivesCollection(t *testing.T) {
	count := func(n int) *int { return &n }
	for _, tc := range []struct {
		flair               any
		sales, buys, legacy *int
	}{
		{"Legacy:101/Buys:2/Sales:37", count(37), count(2), count(101)},
		{"Sales:0/Buys:0/Legacy:0", count(0), count(0), count(0)},
		{" sales : 12 / BUYS:3 ", count(12), count(3), nil},
		{"Legacy:8", nil, nil, count(8)},
		{"Sales:2147483648/Buys:4", nil, count(4), nil},
		{"Moderator", nil, nil, nil},
		{"Sales:-4/Buys:2oops/Legacy:999999999999999999999999", nil, nil, nil},
		{"", nil, nil, nil},
		{nil, nil, nil, nil},
	} {
		t.Run(fmt.Sprint(tc.flair), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				flair, _ := json.Marshal(tc.flair)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"kind":"Listing","data":{"children":[{"kind":"t3","data":{"id":"sale","title":"[WTS] Bottle","author_flair_text":%s}}]}}`, flair)
			}))
			defer server.Close()
			client, err := reddit.NewReadonlyClient()
			if err != nil {
				t.Fatal(err)
			}
			client.BaseURL, _ = url.Parse(server.URL + "/")
			sc := &RedditScraper{client: client}
			for _, fetch := range []func() ([]models.Post, error){
				func() ([]models.Post, error) { return sc.FetchPost("fragranceswap", 25) },
				func() ([]models.Post, error) {
					return sc.SearchPosts(context.Background(), "fragranceswap", "bottle", 25)
				},
			} {
				posts, err := fetch()
				if err != nil || len(posts) != 1 {
					t.Fatalf("posts=%v err=%v", posts, err)
				}
				// The queue uses JSON, so verify missing values remain null there too.
				payload, err := json.Marshal(posts[0])
				if err != nil {
					t.Fatal(err)
				}
				var post models.Post
				if err := json.Unmarshal(payload, &post); err != nil {
					t.Fatal(err)
				}
				wantFlair, _ := tc.flair.(string)
				if post.SellerFlair != wantFlair || !reflect.DeepEqual(post.SellerSales, tc.sales) || !reflect.DeepEqual(post.SellerBuys, tc.buys) || !reflect.DeepEqual(post.SellerLegacy, tc.legacy) {
					t.Fatalf("wrong flair: %+v; want sales=%v buys=%v legacy=%v", post, tc.sales, tc.buys, tc.legacy)
				}
			}
		})
	}
}

func TestFetchSavedPostsByID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/info" || r.URL.Query().Get("id") != "t3_known,t3_missing,t3_zero" {
			t.Errorf("wrong metadata request: %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		// Reddit can omit unavailable posts and return the rest out of order.
		fmt.Fprint(w, `{"kind":"Listing","data":{"children":[
			{"kind":"t3","data":{"id":"zero","subreddit":"decantswap","author":"new_seller","author_flair_text":"Sales:0/Buys:3"}},
			{"kind":"t3","data":{"id":"known","subreddit":"fragranceswap","author":"seller","author_flair_text":"Legacy:8/Buys:2/Sales:37"}}
		]}}`)
	}))
	defer server.Close()
	client, err := reddit.NewReadonlyClient()
	if err != nil {
		t.Fatal(err)
	}
	client.BaseURL, _ = url.Parse(server.URL + "/")
	sc := &RedditScraper{client: client}
	posts, err := sc.FetchPostsByID(context.Background(), []string{"known", "missing", "zero"})
	if err != nil || len(posts) != 2 {
		t.Fatalf("posts=%+v err=%v", posts, err)
	}
	if posts[0].PostID != "zero" || posts[0].Subreddit != "decantswap" || posts[0].SellerUsername != "new_seller" || posts[0].SellerSales == nil || *posts[0].SellerSales != 0 || posts[0].SellerBuys == nil || *posts[0].SellerBuys != 3 {
		t.Fatalf("lost zero or seller identity: %+v", posts[0])
	}
	if posts[1].PostID != "known" || posts[1].Subreddit != "fragranceswap" || posts[1].SellerSales == nil || *posts[1].SellerSales != 37 || posts[1].SellerLegacy == nil || *posts[1].SellerLegacy != 8 {
		t.Fatalf("lost saved-post flair: %+v", posts[1])
	}
	for _, ids := range [][]string{nil, make([]string, 101)} {
		if _, err := sc.FetchPostsByID(context.Background(), ids); err == nil {
			t.Error("accepted invalid metadata batch size")
		}
	}
}
