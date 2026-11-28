package main

import (
	"context"
	"encoding/json"
	"fmt"
	"frag-aggra/internal/database"
	"frag-aggra/internal/models"
	"frag-aggra/internal/pubsub"
	"frag-aggra/internal/routing"
	"frag-aggra/internal/scraper"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func parsePrice(raw string) (*float64, error) {
	if raw == "" {
		return nil, nil
	}
	price, err := strconv.ParseFloat(raw, 64)
	if err != nil || price < 0 || math.IsNaN(price) || math.IsInf(price, 0) {
		return nil, fmt.Errorf("price must be a non-negative number")
	}
	return &price, nil
}

func main() {

	r := chi.NewRouter()

	r.Use(middleware.Logger)
	// Recoverer prevents the server from crashing if a request panics
	r.Use(middleware.Recoverer)

	//set up database repository
	ctx := context.Background()
	dbURL := os.Getenv("DATABASE_URL")

	repo, err := database.New(ctx, dbURL)
	if err != nil {
		log.Fatalf("failed to create repository: %v", err)
	}

	log.Println("Repository created successfully")

	//ping check
	if err := repo.Ping(ctx); err != nil {
		log.Fatalf("failed to ping database: %v", err)
	}
	log.Println("Database connection verified")
	defer repo.Close()

	// Optional: Reddit scraper + RabbitMQ for the search endpoint
	var sc *scraper.RedditScraper
	var rmq *pubsub.RabbitMQClient

	if os.Getenv("REDDIT_CLIENT_ID") != "" {
		if s, err := scraper.New(); err != nil {
			log.Printf("warning: failed to init reddit scraper: %v", err)
		} else {
			sc = s
		}
	}

	if rmqURL := os.Getenv("RABBITMQ_URL"); rmqURL != "" && sc != nil {
		if r, err := pubsub.New(rmqURL); err != nil {
			log.Printf("warning: failed to init RabbitMQ client: %v", err)
		} else {
			rmq = r
			defer rmq.Close()
			if err := rmq.Channel.ExchangeDeclare(routing.ExchangePostDirect, "direct", true, false, false, false, nil); err != nil {
				log.Printf("warning: failed to declare exchange: %v", err)
				rmq = nil
			} else if q, err := rmq.Channel.QueueDeclare(routing.PostQueue, true, false, false, false, nil); err != nil {
				log.Printf("warning: failed to declare queue: %v", err)
				rmq = nil
			} else if err := rmq.Channel.QueueBind(q.Name, routing.PostKey, routing.ExchangePostDirect, false, nil); err != nil {
				log.Printf("warning: failed to bind queue: %v", err)
				rmq = nil
			} else {
				log.Println("Search feature ready")
			}
		}
	}

	r.Route("/api/v1", func(r chi.Router) {

		r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("OK"))
		})

		r.Get("/listings", func(w http.ResponseWriter, r *http.Request) {
			// 1. Parse Query Parameters
			query := r.URL.Query()
			category := models.Category(query.Get("category"))
			if category == "" {
				category = models.Bottle
			}
			if _, err := category.Subreddit(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}

			limit, _ := strconv.Atoi(query.Get("limit"))
			if limit <= 0 {
				limit = 20
			} // default limit
			if limit > 100 {
				limit = 100
			}

			page, _ := strconv.Atoi(query.Get("page"))
			if page <= 0 {
				page = 1
			} // default page

			minPrice, minErr := parsePrice(query.Get("min_price"))
			maxPrice, maxErr := parsePrice(query.Get("max_price"))
			if minErr != nil || maxErr != nil || (minPrice != nil && maxPrice != nil && *minPrice > *maxPrice) || page-1 > math.MaxInt/limit {
				http.Error(w, "invalid price range or page", http.StatusBadRequest)
				return
			}

			// 2. Construct Filter
			filter := database.ListingFilter{
				Category: category,
				Search:   query.Get("q"),
				MinPrice: minPrice,
				MaxPrice: maxPrice,
				SortBy:   query.Get("sort"),
				Limit:    limit,
				Offset:   (page - 1) * limit,
			}

			// 3. Fetch from DB
			listings, err := repo.GetListings(r.Context(), filter)
			if err != nil {
				http.Error(w, "Failed to fetch listings", http.StatusInternalServerError)
				return
			}

			total, err := repo.CountListings(r.Context(), filter)
			if err != nil {
				log.Printf("failed to count listings: %v", err)
				http.Error(w, "Failed to count listings", http.StatusInternalServerError)
				return
			}

			// 4. Return standardized JSON response
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"data": listings,
				"meta": map[string]any{
					"page":        page,
					"limit":       limit,
					"total_count": total,
				},
			})
		})

		r.Post("/search", func(w http.ResponseWriter, r *http.Request) {
			if sc == nil || rmq == nil {
				http.Error(w, "search not available: missing reddit or rabbitmq config", http.StatusServiceUnavailable)
				return
			}

			var req struct {
				Keyword  string          `json:"keyword"`
				Limit    int             `json:"limit"`
				Category models.Category `json:"category"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Keyword) == "" {
				http.Error(w, "invalid request: keyword required", http.StatusBadRequest)
				return
			}
			if req.Category == "" {
				req.Category = models.Bottle
			}
			subreddit, err := req.Category.Subreddit()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.Limit <= 0 || req.Limit > 100 {
				req.Limit = 25
			}

			posts, err := sc.SearchPosts(r.Context(), subreddit, req.Keyword, req.Limit)
			if err != nil {
				log.Printf("failed to search reddit: %v", err)
				http.Error(w, "failed to search reddit", http.StatusInternalServerError)
				return
			}

			queued := 0
			for _, post := range posts {
				if err := rmq.Publish2JSON(routing.ExchangePostDirect, routing.PostKey, post, r.Context()); err != nil {
					log.Printf("failed to publish post %s: %v", post.PostID, err)
				} else {
					queued++
				}
			}

			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"queued":   queued,
				"found":    len(posts),
				"keyword":  req.Keyword,
				"category": req.Category,
			})
		})
	})
	// Serve the same frontend locally without requiring the production TLS proxy.
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "frontend/index.html")
	})

	// 5. Start the Server
	// IMPORTANT: This must match the EXPOSE 8080 in your Dockerfile
	fmt.Println("Server running on port 8080...")
	log.Fatal(http.ListenAndServe(":8080", r))
}
