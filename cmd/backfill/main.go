package main

import (
	"context"
	"flag"
	"frag-aggra/internal/models"
	"frag-aggra/internal/pubsub"
	"frag-aggra/internal/routing"
	"frag-aggra/internal/scraper"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
)

func main() {
	category := flag.String("category", "bottle", "portal to backfill: bottle or decant")
	maxPosts := flag.Int("max-posts", 1000, "maximum number of [WTS] posts to queue (must be positive)")
	maxAge := flag.Duration("max-age", 14*24*time.Hour, "maximum post age, e.g. 24h or 336h; 0 disables the age cutoff")
	flag.Parse()
	if *maxPosts <= 0 {
		log.Fatal("max-posts must be positive")
	}
	if *maxAge < 0 {
		log.Fatal("max-age must not be negative")
	}
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments; use -h for backfill options")
	}
	subreddit, err := models.Category(*category).Subreddit()
	if err != nil {
		log.Fatal(err)
	}
	log.Println("Starting one-time backfill job...")

	//grabbing all the environment variables
	_ = godotenv.Load(".env")

	//get the context
	ctx := context.Background()
	rmqUrl := os.Getenv("RABBITMQ_URL")
	if rmqUrl == "" {
		log.Fatal("RABBITMQ_URL not set")
	}

	limit := os.Getenv("REDDIT_FETCH_LIMIT")
	if limit == "" {
		log.Fatal("REDDIT_FETCH_LIMIT not set")
	}
	limitInt, err := strconv.Atoi(limit)
	if err != nil {
		log.Printf("invalid REDDIT_FETCH_LIMIT configuration %q, defaulting to 5: %v", limit, err)
		limitInt = 5
	}
	if limitInt <= 0 || limitInt > 100 {
		log.Printf("REDDIT_FETCH_LIMIT %d out of range [1, 100], defaulting to 5", limitInt)
		limitInt = 5
	}

	// init a scraper
	scraper, err := scraper.New()
	if err != nil {
		log.Fatalf("Failed to init reddit scraper: %v", err)
	}

	// Possible TODO: defer close the scraper, look at the documentation.

	//get the rabbitmq client
	rmq, err := pubsub.New(rmqUrl)
	if err != nil {
		log.Fatalf("Failed to innit RabbitMQ Client: %v", err)
	}
	defer rmq.Close()

	// TODO: set the exchange and key to be environment variable
	exchange := routing.ExchangePostDirect
	key := routing.PostKey
	queue := routing.PostQueue

	// declare the exchange
	// safe to do indempotently
	err = rmq.Channel.ExchangeDeclare(
		exchange, //name
		"direct", //type
		true,     // durability
		false,    // autoDelete
		false,    // internal?
		false,    //no wait
		nil,
	)
	if err != nil {
		log.Printf("Error declaring the exchange: %v", err)
	}

	//declare the queue
	q, err := rmq.Channel.QueueDeclare(
		queue, //queue name
		true,  //durable
		false, //delete when unused
		false, //exclusive
		false, //nowait
		nil,
	)
	if err != nil {
		log.Fatalf("Failed to declare queue: %v", err)
	}

	//Bind the queue
	err = rmq.Channel.QueueBind(
		q.Name,
		key,
		exchange,
		false, nil,
	)
	if err != nil {
		log.Fatalf("Failed to bind queue with exchange: %v", err)
	}

	var cutoffDate time.Time
	if *maxAge > 0 {
		cutoffDate = time.Now().Add(-*maxAge)
	}
	log.Printf("Backfilling r/%s: max posts=%d, max age=%s (0s means no age cutoff)", subreddit, *maxPosts, *maxAge)
	totalPublished, err := backfill(ctx, scraper, subreddit, limitInt, *maxPosts, cutoffDate, func(post models.Post) error {
		return rmq.Publish2JSON(exchange, key, post, ctx)
	})
	if err != nil {
		log.Fatalf("Backfill stopped after queuing %d jobs: %v", totalPublished, err)
	}
	log.Printf("Backfill complete. Queued %d total jobs; worker parsing may still be pending", totalPublished)
}

type postSource interface {
	FetchPaginatedPosts(context.Context, string, int, string) ([]*scraper.RedditPost, error)
	ContainsWTS(string) bool
}

func backfill(ctx context.Context, source postSource, subreddit string, pageSize, maxPostLimit int, cutoffDate time.Time, publish func(models.Post) error) (int, error) {
	totalPublished := 0
	afterToken := ""

	for totalPublished < maxPostLimit {
		log.Printf("Fetching page of posts (after: %s)...", afterToken)

		posts, err := source.FetchPaginatedPosts(ctx, subreddit, pageSize, afterToken)
		if err != nil {
			return totalPublished, err
		}
		if len(posts) == 0 {
			log.Println("No more posts found, exiting...")
			break
		}

		for _, post := range posts {
			if !cutoffDate.IsZero() && post.Created.Time.Before(cutoffDate) {
				log.Println("Hit age cutoff, stopping backfill")
				return totalPublished, nil
			}

			if !source.ContainsWTS(post.Title) && !source.ContainsWTS(post.Body) {
				continue
			}

			job_post := post.ListingPost(subreddit)

			err := publish(job_post)
			if err != nil {
				return totalPublished, err
			}
			totalPublished++
			log.Printf("Queued post ID %s", post.ID)
			if totalPublished >= maxPostLimit {
				return totalPublished, nil
			}
		}

		afterToken = posts[len(posts)-1].FullID
		log.Printf("Published %d jobs so far. Sleeping for 2s...", totalPublished)
		time.Sleep(2 * time.Second) // Being nice to Reddit's API
	}

	return totalPublished, nil
}
