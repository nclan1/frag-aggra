package database_test

import (
	"context"
	"fmt"
	"frag-aggra/internal/database"
	"frag-aggra/internal/models"
	"net/url"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPortalListings(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	schema := fmt.Sprintf("portal_test_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema+"; SET search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	apply := func(file string) {
		t.Helper()
		sql, err := os.ReadFile("../../migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	apply("000001_create_listings_table.up.sql")
	if _, err := conn.Exec(ctx, `INSERT INTO posts (reddit_id, url) VALUES ('legacy', 'https://reddit.com/legacy');
		INSERT INTO listings (post_id, name, size, price) SELECT id, 'Legacy mixed listing', '5ml', '$1' FROM posts`); err != nil {
		t.Fatal(err)
	}
	apply("000002_add_post_source.up.sql")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	repo, err := database.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	post := func(id, source string) models.Post {
		return models.Post{PostID: id, Subreddit: source, URL: "https://www.reddit.com/r/" + source + "/comments/" + id, SellerUsername: "seller", Title: "[WTS] fragrances", Body: "Original sale text"}
	}
	listing := func(name string, sizes, prices []string) models.FragranceListing {
		return models.FragranceListing{Perfumes: []models.Perfume{{Name: name, Sizes: sizes, Prices: prices}}}
	}
	bottle := post("bottle", "fragranceswap")
	bottleListing := listing("Tom Ford Tobacco Vanille", []string{"8/100ml", "100ml", "50ml"}, []string{"$19.50", "$120", "See Spreadsheet"})
	if err := repo.InsertItem(ctx, bottle, bottleListing); err != nil {
		t.Fatal(err)
	}
	if err := repo.InsertItem(ctx, post("decant", "decantswap"), listing("Tom Ford Tobacco Vanille", []string{"10ml"}, []string{"$27"})); err != nil {
		t.Fatal(err)
	}
	// Redelivery and concurrent workers must preserve exactly one set of offers.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := repo.InsertItem(ctx, bottle, bottleListing); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	price := func(value float64) *float64 { return &value }
	for _, tc := range []struct {
		name   string
		filter database.ListingFilter
		prices []string
		total  int
	}{
		{"default bottles", database.ListingFilter{SortBy: "price_asc"}, []string{"$19.50", "$120", "See Spreadsheet"}, 3},
		{"decants only", database.ListingFilter{Category: models.Decant}, []string{"$27"}, 1},
		{"descending unpriced last", database.ListingFilter{Category: models.Bottle, SortBy: "price_desc"}, []string{"$120", "$19.50", "See Spreadsheet"}, 3},
		{"inclusive price boundaries", database.ListingFilter{Category: models.Bottle, MinPrice: price(19.50), MaxPrice: price(19.50)}, []string{"$19.50"}, 1},
		{"no decant leakage", database.ListingFilter{Category: models.Bottle, MinPrice: price(20), MaxPrice: price(30)}, []string{}, 0},
		{"zero is a real bound", database.ListingFilter{Category: models.Bottle, MaxPrice: price(0)}, []string{}, 0},
		{"case insensitive search", database.ListingFilter{Category: models.Decant, Search: "tObAcCo"}, []string{"$27"}, 1},
		{"pagination count", database.ListingFilter{Category: models.Bottle, SortBy: "price_asc", Limit: 1, Offset: 1}, []string{"$120"}, 3},
		{"empty search", database.ListingFilter{Category: models.Decant, Search: "missing"}, []string{}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := repo.GetListings(ctx, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			prices := []string{}
			for _, item := range items {
				prices = append(prices, item.Price)
				category := tc.filter.Category
				if category == "" {
					category = models.Bottle
				}
				source, _ := category.Subreddit()
				if item.Category != category || item.Subreddit != source {
					t.Fatalf("wrong portal: %+v", item)
				}
			}
			if !reflect.DeepEqual(prices, tc.prices) {
				t.Errorf("prices %v; want %v", prices, tc.prices)
			}
			if total, err := repo.CountListings(ctx, tc.filter); err != nil || total != tc.total {
				t.Errorf("count %d, %v; want %d", total, err, tc.total)
			}
		})
	}
	if err := repo.InsertItem(ctx, post("bad-source", ""), bottleListing); err == nil {
		t.Error("accepted job without source")
	}
	if _, err := repo.GetListings(ctx, database.ListingFilter{Category: "unknown"}); err == nil {
		t.Error("accepted unknown portal")
	}
	if err := repo.InsertItem(ctx, post("bad-arrays", "decantswap"), listing("Invalid", []string{"5ml", "10ml"}, []string{"$10"})); err == nil {
		t.Error("accepted mismatched sizes and prices")
	}
	if exists, err := repo.PostExists(ctx, "bad-arrays"); err != nil || exists {
		t.Fatalf("failed insert marked processed: exists=%v, err=%v", exists, err)
	}
	var title, body string
	if err := conn.QueryRow(ctx, `SELECT title, body FROM posts WHERE reddit_id = 'bottle'`).Scan(&title, &body); err != nil || title != bottle.Title || body != bottle.Body {
		t.Fatalf("raw post was not preserved: title=%q body=%q err=%v", title, body, err)
	}
	apply("000002_add_post_source.down.sql")
	var legacyCount int
	if err := conn.QueryRow(ctx, `SELECT COUNT(*) FROM posts WHERE reddit_id = 'legacy'`).Scan(&legacyCount); err != nil || legacyCount != 1 {
		t.Fatalf("migration lost legacy post: count=%d err=%v", legacyCount, err)
	}
}
