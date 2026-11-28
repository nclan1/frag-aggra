package database

import (
	"context"
	"errors"
	"fmt"
	"frag-aggra/internal/models"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Repository struct {
	dbpool *pgxpool.Pool
}

type ListingFilter struct {
	Category models.Category
	MinPrice *float64
	MaxPrice *float64
	Search   string
	SortBy   string
	Limit    int
	Offset   int
}

type ListingResponse struct {
	ID        int             `json:"id"`
	Name      string          `json:"name"`
	Size      string          `json:"size"`
	Price     string          `json:"price"`
	Seller    string          `json:"seller"`
	URL       string          `json:"url"`
	Subreddit string          `json:"subreddit"`
	Category  models.Category `json:"category"`
	CreatedAt time.Time       `json:"created_at"`
}

func New(ctx context.Context, connString string) (*Repository, error) {
	if connString == "" {
		return nil, fmt.Errorf("connection string is empty")
	}
	pool, err := pgxpool.New(ctx, connString)
	if err != nil {
		return nil, fmt.Errorf("failed to create connection pool: %w", err)
	}
	return &Repository{dbpool: pool}, nil
}

// A guarded cast keeps unpriced spreadsheet entries out of numeric comparisons.
const numericPrice = `CASE WHEN l.price ~ '^\$[0-9]+(\.[0-9]+)?$' THEN SUBSTRING(l.price FROM 2)::numeric END`

func listingWhere(filter ListingFilter) (string, []any, error) {
	if filter.Category == "" {
		filter.Category = models.Bottle
	}
	subreddit, err := filter.Category.Subreddit()
	if err != nil {
		return "", nil, err
	}
	conditions := []string{"p.subreddit = $1"}
	args := []any{subreddit}
	if filter.Search != "" {
		args = append(args, "%"+filter.Search+"%")
		conditions = append(conditions, fmt.Sprintf("l.name ILIKE $%d", len(args)))
	}
	if filter.MinPrice != nil {
		args = append(args, *filter.MinPrice)
		conditions = append(conditions, fmt.Sprintf("(%s) >= $%d", numericPrice, len(args)))
	}
	if filter.MaxPrice != nil {
		args = append(args, *filter.MaxPrice)
		conditions = append(conditions, fmt.Sprintf("(%s) <= $%d", numericPrice, len(args)))
	}
	return " WHERE " + strings.Join(conditions, " AND "), args, nil
}

func (r *Repository) GetListings(ctx context.Context, filter ListingFilter) ([]ListingResponse, error) {
	where, args, err := listingWhere(filter)
	if err != nil {
		return nil, err
	}
	query := `SELECT l.id, l.name, COALESCE(l.size, ''), COALESCE(l.price, ''),
		COALESCE(p.seller_username, ''), p.url, p.subreddit, l.created_at
		FROM listings l JOIN posts p ON l.post_id = p.id` + where
	switch filter.SortBy {
	case "price_asc":
		query += " ORDER BY (" + numericPrice + ") ASC NULLS LAST, l.id DESC"
	case "price_desc":
		query += " ORDER BY (" + numericPrice + ") DESC NULLS LAST, l.id DESC"
	case "name_asc":
		query += " ORDER BY LOWER(l.name), l.id DESC"
	default:
		query += " ORDER BY l.created_at DESC, l.id DESC"
	}
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if filter.Offset > 0 {
		args = append(args, filter.Offset)
		query += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	rows, err := r.dbpool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query listings: %w", err)
	}
	defer rows.Close()
	listings := []ListingResponse{}
	for rows.Next() {
		var l ListingResponse
		if err := rows.Scan(&l.ID, &l.Name, &l.Size, &l.Price, &l.Seller, &l.URL, &l.Subreddit, &l.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan listing: %w", err)
		}
		l.Category, _ = models.CategoryForSubreddit(l.Subreddit)
		listings = append(listings, l)
	}
	return listings, rows.Err()
}

func (r *Repository) CountListings(ctx context.Context, filter ListingFilter) (int, error) {
	where, args, err := listingWhere(filter)
	if err != nil {
		return 0, err
	}
	var count int
	err = r.dbpool.QueryRow(ctx, `SELECT COUNT(*) FROM listings l JOIN posts p ON l.post_id = p.id`+where, args...).Scan(&count)
	return count, err
}

func (r *Repository) Close() {
	if r != nil && r.dbpool != nil {
		r.dbpool.Close()
	}
}

func (r *Repository) PostExists(ctx context.Context, redditID string) (bool, error) {
	var exists bool
	err := r.dbpool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM posts WHERE reddit_id=$1)`, redditID).Scan(&exists)
	return exists, err
}

func (r *Repository) QueryRows(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return r.dbpool.Query(ctx, query, args...)
}

func (r *Repository) InsertItem(ctx context.Context, post models.Post, listing models.FragranceListing) error {
	if _, err := models.CategoryForSubreddit(post.Subreddit); err != nil {
		return err
	}
	rows := [][]any{}
	for _, perfume := range listing.Perfumes {
		if len(perfume.Sizes) != len(perfume.Prices) {
			return fmt.Errorf("mismatched sizes and prices for %q", perfume.Name)
		}
		for i, size := range perfume.Sizes {
			rows = append(rows, []any{nil, perfume.Name, size, perfume.Prices[i]})
		}
	}
	tx, err := r.dbpool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var postID int64
	err = tx.QueryRow(ctx, `INSERT INTO posts (reddit_id, url, seller_username, subreddit, title, body)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (reddit_id) DO NOTHING RETURNING id`,
		post.PostID, post.URL, post.SellerUsername, post.Subreddit, post.Title, post.Body).Scan(&postID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Concurrent workers and RabbitMQ redelivery must not duplicate offers.
		return tx.Commit(ctx)
	}
	if err != nil {
		return fmt.Errorf("failed to insert post: %w", err)
	}
	for _, row := range rows {
		row[0] = postID
	}
	if len(rows) > 0 {
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"listings"}, []string{"post_id", "name", "size", "price"}, pgx.CopyFromRows(rows))
		if err != nil {
			return fmt.Errorf("failed to insert listings: %w", err)
		}
	}
	return tx.Commit(ctx)
}

func (r *Repository) Ping(ctx context.Context) error {
	return r.dbpool.Ping(ctx)
}
