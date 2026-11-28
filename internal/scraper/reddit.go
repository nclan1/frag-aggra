package scraper

import (
	"context"
	"fmt"
	"frag-aggra/internal/models"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/vartanbeno/go-reddit/v2/reddit"
)

var wtsRe = regexp.MustCompile(`(?i)\[wts\]`)
var flairCountRe = regexp.MustCompile(`(?i)^\s*(sales|buys|legacy)\s*:\s*([0-9]+)\s*$`)

// Reddit's Post type omits author_flair_text. Decode it alongside the post
// using the same authenticated client, without an extra request per seller.
type RedditPost struct {
	reddit.Post
	AuthorFlairText string `json:"author_flair_text"`
}

func (p *RedditPost) ListingPost(subreddit string) models.Post {
	post := models.Post{
		PostID: p.ID, Subreddit: subreddit,
		URL:   "https://www.reddit.com" + p.Permalink,
		Title: p.Title, Body: p.Body, SellerUsername: p.Author,
		SellerFlair: p.AuthorFlairText,
	}
	for _, field := range strings.Split(p.AuthorFlairText, "/") {
		match := flairCountRe.FindStringSubmatch(field)
		if match == nil {
			continue
		}
		value, err := strconv.ParseInt(match[2], 10, 32)
		if err != nil {
			continue
		}
		count := int(value)
		switch strings.ToLower(match[1]) {
		case "sales":
			post.SellerSales = &count
		case "buys":
			post.SellerBuys = &count
		case "legacy":
			post.SellerLegacy = &count
		}
	}
	return post
}

type RedditScraper struct {
	client *reddit.Client
}

func New() (*RedditScraper, error) {

	credentials := reddit.Credentials{
		ID:       os.Getenv("REDDIT_CLIENT_ID"),
		Secret:   os.Getenv("REDDIT_CLIENT_SECRET"),
		Username: os.Getenv("REDDIT_USERNAME"),
		Password: os.Getenv("REDDIT_PASSWORD"),
	}

	client, err := reddit.NewClient(credentials)
	if err != nil {
		return nil, err
	}

	return &RedditScraper{
		client: client,
	}, nil
}

func (r *RedditScraper) FetchPost(subreddit string, limit int) ([]models.Post, error) {

	if limit <= 0 {
		limit = 5
	}

	posts, err := r.FetchPaginatedPosts(context.Background(), subreddit, limit, "")

	if err != nil {
		return nil, err
	}

	log.Print("Grabbing ", limit, " posts")
	var job_postings []models.Post
	for _, post := range posts {

		// only include posts that contain [WTS] (case-insensitive) in title or body
		if !r.ContainsWTS(post.Title) && !r.ContainsWTS(post.Body) {
			log.Printf("Skipping post %s without [WTS] in title or body", post.ID)
			continue
		}
		//grab post_id first

		job_posting := post.ListingPost(subreddit)

		job_postings = append(job_postings, job_posting)
	}

	return job_postings, nil

}

func (r *RedditScraper) FetchPaginatedPosts(ctx context.Context, subreddit string, limit int, afterToken string) ([]*RedditPost, error) {
	return r.fetchPosts(ctx, "r/"+url.PathEscape(subreddit)+"/new", url.Values{"limit": {strconv.Itoa(limit)}, "after": {afterToken}})
}

func (r *RedditScraper) SearchPosts(ctx context.Context, subreddit, keyword string, limit int) ([]models.Post, error) {
	if limit <= 0 {
		limit = 25
	}

	posts, err := r.fetchPosts(ctx, "r/"+url.PathEscape(subreddit)+"/search", url.Values{
		"limit": {strconv.Itoa(limit)}, "q": {keyword}, "restrict_sr": {"true"}, "sort": {"new"},
	})
	if err != nil {
		return nil, err
	}

	var results []models.Post
	for _, post := range posts {
		if !r.ContainsWTS(post.Title) && !r.ContainsWTS(post.Body) {
			continue
		}
		results = append(results, post.ListingPost(subreddit))
	}
	return results, nil
}

// FetchPostsByID retrieves metadata for saved posts without traversing recent
// subreddit history or sending their bodies to the parser.
func (r *RedditScraper) FetchPostsByID(ctx context.Context, ids []string) ([]models.Post, error) {
	if len(ids) == 0 || len(ids) > 100 {
		return nil, fmt.Errorf("provide between 1 and 100 post IDs")
	}
	fullIDs := make([]string, len(ids))
	for i, id := range ids {
		fullIDs[i] = "t3_" + id
	}
	posts, err := r.fetchPosts(ctx, "api/info", url.Values{"id": {strings.Join(fullIDs, ",")}})
	if err != nil {
		return nil, err
	}
	results := make([]models.Post, 0, len(posts))
	for _, post := range posts {
		results = append(results, post.ListingPost(post.SubredditName))
	}
	return results, nil
}

func (r *RedditScraper) fetchPosts(ctx context.Context, path string, params url.Values) ([]*RedditPost, error) {
	req, err := r.client.NewRequest(http.MethodGet, path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var listing struct {
		Data struct {
			Children []struct {
				Kind string      `json:"kind"`
				Data *RedditPost `json:"data"`
			} `json:"children"`
		} `json:"data"`
	}
	if _, err := r.client.Do(ctx, req, &listing); err != nil {
		return nil, err
	}
	var posts []*RedditPost
	for _, child := range listing.Data.Children {
		if child.Kind == "t3" && child.Data != nil {
			posts = append(posts, child.Data)
		}
	}
	return posts, nil
}

func (r *RedditScraper) ContainsWTS(s string) bool {
	return wtsRe.MatchString(s)
}
