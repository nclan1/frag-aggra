package main

import (
	"context"
	"encoding/json"
	"fmt"
	"frag-aggra/internal/database"
	"frag-aggra/internal/models"
	"frag-aggra/internal/parser"
	"frag-aggra/internal/pubsub"
	"frag-aggra/internal/routing"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
)

func main() {
	_ = godotenv.Load()

	// Create database connection
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dbURL := os.Getenv("DATABASE_URL")

	rmqUrl := os.Getenv("RABBITMQ_URL")
	if rmqUrl == "" {
		log.Fatal("RABBITMQ_URL not set")
	}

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

	log.Printf("Initializing the parser...")
	p, err := parser.New()
	if err != nil {
		log.Fatalf("failed to create parser: %v", err)
	}
	log.Println("Parser created successfully")

	// connect to the rabbitmq
	log.Print("Connecting to RabbitMQ...")
	rmq, err := pubsub.New(rmqUrl)
	if err != nil {
		log.Fatalf("Failed to innit RabbitMQ Client: %v", err)
	}
	log.Print("RabbitMQ connection established")
	defer rmq.Close()

	queue := routing.PostQueue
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

	log.Printf("Grabbing 1 post from queue in rabbitmq")

	msgs, err := rmq.ConsumeFromClient(q.Name)
	if err != nil {
		log.Fatalf("Error consuming queue: %v", err)
	}

	for {
		select {
		case <-ctx.Done():
			log.Println("Shutting down...")
			return
		case msg, ok := <-msgs:
			if !ok {
				log.Println("RabbitMQ consumer closed")
				return
			}
			var post models.Post
			if err := json.Unmarshal(msg.Body, &post); err != nil {
				log.Printf("bad json: %v", err)
				msg.Nack(false, false) //drop, dont requeu garbage
				continue
			}
			if _, err := models.CategoryForSubreddit(post.Subreddit); err != nil {
				log.Printf("rejecting job without a supported source: %v", err)
				msg.Nack(false, false)
				continue
			}
			if err := processPost(ctx, repo, p, post); err != nil {
				log.Printf("failed to process post %s: %v", post.PostID, err)
				msg.Nack(false, true)
				continue
			}
			msg.Ack(false)
		}
	}
}

func processPost(ctx context.Context, repo *database.Repository, p *parser.Parser, post models.Post) error {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Second)
	defer cancel()
	claim, err := repo.ClaimPost(ctx, post)
	if err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	if claim == nil {
		log.Printf("Post %s already saved, skipping", post.PostID)
		return nil
	}
	defer claim.Close()

	log.Printf("Parsing post %s: %s", post.PostID, post.Title)
	listing, err := p.ParsePostContent(ctx, post.Title+"\n"+post.Body)
	if err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	if listing == nil {
		return fmt.Errorf("parser returned nil")
	}
	if err := claim.Save(ctx, *listing); err != nil {
		return fmt.Errorf("save: %w", err)
	}
	log.Printf("Finished parsing post %s", post.PostID)
	return nil
}
