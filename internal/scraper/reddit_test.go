package scraper

import (
	"context"
	"fmt"
	"frag-aggra/internal/models"
	"net/http"
	"net/http/httptest"
	"net/url"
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
