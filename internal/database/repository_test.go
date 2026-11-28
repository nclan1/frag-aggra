package database_test

import (
	"context"
	"errors"
	"fmt"
	"frag-aggra/internal/database"
	"frag-aggra/internal/models"
	"net/url"
	"os"
	"reflect"
	"strings"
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
	apply("000003_add_seller_flair.up.sql")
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
	sales, buys, legacy := 37, 0, 101
	bottle.SellerFlair = "Legacy:101/Buys:0/Sales:37"
	bottle.SellerSales, bottle.SellerBuys, bottle.SellerLegacy = &sales, &buys, &legacy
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
				if category == models.Bottle {
					if item.SellerFlair != bottle.SellerFlair || !reflect.DeepEqual(item.SellerSales, &sales) || !reflect.DeepEqual(item.SellerBuys, &buys) || !reflect.DeepEqual(item.SellerLegacy, &legacy) {
						t.Fatalf("lost seller flair: %+v", item)
					}
				} else if item.SellerFlair != "" || item.SellerSales != nil || item.SellerBuys != nil || item.SellerLegacy != nil {
					t.Fatalf("missing flair became transaction counts: %+v", item)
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
	t.Run("flair-only backfill", func(t *testing.T) {
		missing, err := repo.PostsMissingSellerFlair(ctx)
		if err != nil || len(missing) != 1 || missing[0].PostID != "decant" || missing[0].Subreddit != "decantswap" || missing[0].SellerUsername != "seller" {
			t.Fatalf("missing-flair candidates: %+v, %v", missing, err)
		}
		before, err := repo.GetListings(ctx, database.ListingFilter{Category: models.Decant})
		if err != nil {
			t.Fatal(err)
		}
		zero, five := 0, 5
		update := missing[0]
		update.SellerFlair, update.SellerSales, update.SellerBuys = "Sales:0/Buys:5", &zero, &five
		// A deleted/changed author, wrong community, or unknown post cannot be written.
		for _, change := range []func(*models.Post){
			func(p *models.Post) { p.SellerUsername = "[deleted]" },
			func(p *models.Post) { p.Subreddit = "fragranceswap" },
			func(p *models.Post) { p.PostID = "not-saved" },
		} {
			wrong := update
			change(&wrong)
			if saved, err := repo.SaveMissingSellerFlair(ctx, wrong); err != nil || saved {
				t.Fatalf("updated mismatched post: saved=%v err=%v", saved, err)
			}
		}
		if saved, err := repo.SaveMissingSellerFlair(ctx, update); err != nil || !saved {
			t.Fatalf("backfill: saved=%v err=%v", saved, err)
		}
		update.SellerSales = &five
		if saved, err := repo.SaveMissingSellerFlair(ctx, update); err != nil || saved {
			t.Fatalf("overwrote existing snapshot: saved=%v err=%v", saved, err)
		}
		after, err := repo.GetListings(ctx, database.ListingFilter{Category: models.Decant})
		if err != nil || len(after) != 1 {
			t.Fatalf("backfilled offers: %+v %v", after, err)
		}
		before[0].SellerFlair, before[0].SellerSales, before[0].SellerBuys = "Sales:0/Buys:5", &zero, &five
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("backfill changed offers or lost counts: before=%+v after=%+v", before, after)
		}
		if err := conn.QueryRow(ctx, `SELECT title, body FROM posts WHERE reddit_id = 'decant'`).Scan(&title, &body); err != nil || title != "[WTS] fragrances" || body != "Original sale text" {
			t.Fatalf("backfill changed original text: %q %q %v", title, body, err)
		}
		if missing, err := repo.PostsMissingSellerFlair(ctx); err != nil || len(missing) != 0 {
			t.Fatalf("backfilled posts still candidates: %+v %v", missing, err)
		}
	})
	t.Run("exclusive parsing claims", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		// A separate worker pool with one connection must be able to claim and save.
		q.Set("pool_max_conns", "1")
		u.RawQuery = q.Encode()
		other, err := database.New(ctx, u.String())
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		job := post("claimed", "fragranceswap")
		job.SellerFlair, job.SellerSales, job.SellerBuys = "Sales:37/Buys:0", &sales, &buys
		first, err := repo.ClaimPost(ctx, job)
		if err != nil || first == nil {
			t.Fatalf("first claim: %v, %v", first, err)
		}
		defer first.Close()
		waitCtx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
		duplicate, err := other.ClaimPost(waitCtx, job)
		stop()
		if duplicate != nil {
			duplicate.Close()
			t.Fatal("two workers claimed the same unsaved post")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("duplicate did not wait for the owner: %v", err)
		}
		independent, err := other.ClaimPost(ctx, post("independent", "decantswap"))
		if err != nil || independent == nil {
			t.Fatalf("different post blocked by first claim: %v, %v", independent, err)
		}
		if err := independent.Save(ctx, models.FragranceListing{}); err != nil {
			independent.Close()
			t.Fatal(err)
		}
		independent.Close()

		// Queued duplicates must recheck after the first worker commits.
		type result struct {
			claim *database.PostClaim
			err   error
		}
		waiting := make(chan result, 1)
		go func() {
			claim, err := other.ClaimPost(ctx, job)
			waiting <- result{claim, err}
		}()
		if err := first.Save(ctx, listing("Claimed offer", []string{"30ml"}, []string{"$43"})); err != nil {
			t.Fatal(err)
		}
		got := <-waiting
		if got.claim != nil {
			got.claim.Close()
		}
		if got.err != nil || got.claim != nil {
			t.Fatalf("saved duplicate should skip parsing: %+v", got)
		}
		items, err := repo.GetListings(ctx, database.ListingFilter{Search: "Claimed offer"})
		if err != nil || len(items) != 1 || items[0].Price != "$43" {
			t.Fatalf("claimed save: %+v, %v", items, err)
		}
		if items[0].SellerFlair != job.SellerFlair || !reflect.DeepEqual(items[0].SellerSales, &sales) || !reflect.DeepEqual(items[0].SellerBuys, &buys) || items[0].SellerLegacy != nil {
			t.Fatalf("claimed save lost flair: %+v", items[0])
		}

		// Parse failures and failed writes must release ownership without marking saved.
		for _, failSave := range []bool{false, true} {
			retryJob := post(fmt.Sprintf("retry-%t", failSave), "decantswap")
			failed, err := repo.ClaimPost(ctx, retryJob)
			if err != nil || failed == nil {
				t.Fatalf("initial retry claim: %v, %v", failed, err)
			}
			if failSave {
				// Fail the listing COPY after the post INSERT, testing atomic rollback.
				if err := failed.Save(ctx, listing(strings.Repeat("x", 256), []string{"5ml"}, []string{"$7"})); err == nil {
					failed.Close()
					t.Fatal("accepted oversized listing name")
				}
			}
			failed.Close()
			retry, err := other.ClaimPost(ctx, retryJob)
			if err != nil || retry == nil {
				t.Fatalf("failed job could not be reclaimed: %v, %v", retry, err)
			}
			retry.Close()
		}
	})
	apply("000003_add_seller_flair.down.sql")
	apply("000002_add_post_source.down.sql")
	var legacyCount int
	if err := conn.QueryRow(ctx, `SELECT COUNT(*) FROM posts WHERE reddit_id = 'legacy'`).Scan(&legacyCount); err != nil || legacyCount != 1 {
		t.Fatalf("migration lost legacy post: count=%d err=%v", legacyCount, err)
	}
}
