// backfill-flair fills missing seller history without enqueuing parser jobs.
package main

import (
	"context"
	"flag"
	"fmt"
	"frag-aggra/internal/database"
	"frag-aggra/internal/models"
	"frag-aggra/internal/scraper"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
)

func main() {
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected arguments; backfill-flair updates missing seller history for both communities")
	}
	_ = godotenv.Load()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	repo, err := database.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer repo.Close()
	sc, err := scraper.New()
	if err != nil {
		return err
	}
	posts, err := repo.PostsMissingSellerFlair(ctx)
	if err != nil {
		return err
	}
	log.Printf("Found %d posts missing seller flair; no parser jobs will be queued", len(posts))
	// Take one snapshot of candidate IDs so new ingestion and unavailable flair
	// cannot make this run loop indefinitely. Reddit allows up to 100 IDs/request.
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	updated, unavailable, skipped := 0, 0, 0
	for start := 0; start < len(posts); start += 100 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		end := min(start+100, len(posts))
		ids := make([]string, 0, end-start)
		expected := make(map[string]models.Post, end-start)
		for _, post := range posts[start:end] {
			ids = append(ids, post.PostID)
			expected[post.PostID] = post
		}
		batchCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		fetched, err := sc.FetchPostsByID(batchCtx, ids)
		if err == nil {
			for _, post := range fetched {
				original, ok := expected[post.PostID]
				if !ok || post.Subreddit != original.Subreddit || post.SellerUsername != original.SellerUsername {
					continue
				}
				delete(expected, post.PostID)
				var saved bool
				saved, err = repo.SaveMissingSellerFlair(batchCtx, post)
				if err != nil {
					break
				}
				if !saved {
					skipped++
				} else if post.SellerSales == nil && post.SellerBuys == nil && post.SellerLegacy == nil {
					unavailable++
				} else {
					updated++
				}
			}
		}
		cancel()
		if err != nil {
			return fmt.Errorf("backfill stopped after %d posts: %w (completed updates are preserved; rerun to resume missing history)", start, err)
		}
		skipped += len(expected)
		log.Printf("Checked %d/%d posts: %d with counts, %d without recognized counts, %d skipped/missing", end, len(posts), updated, unavailable, skipped)
	}
	log.Printf("Flair backfill complete: %d with counts, %d without recognized counts, %d skipped/missing", updated, unavailable, skipped)
	return nil
}
