// Package mongodb keeps the raw click events in MongoDB: many small documents,
// written in batches, never changed, and removed by a TTL index after 90 days.
package mongodb

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/jh2wnemwx/rd-linkforge/internal/click"
)

const (
	collection = "clicks"
	// clickTTL is how long a click is kept before MongoDB removes it.
	clickTTL = 90 * 24 * time.Hour
)

// ClickStore is the click.Store of MongoDB. It is safe for concurrent use.
type ClickStore struct {
	clicks *mongo.Collection
}

var _ click.Store = (*ClickStore)(nil)

// clickDoc is the stored form of a click, so the field names in the database
// do not depend on the Go struct.
type clickDoc struct {
	Code      string    `bson:"code"`
	TS        time.Time `bson:"ts"`
	IPHash    string    `bson:"ip_hash"`
	UserAgent string    `bson:"user_agent"`
	Referer   string    `bson:"referer"`
	Country   string    `bson:"country"`
}

// NewClickStore uses the collection "clicks" of db.
func NewClickStore(db *mongo.Database) *ClickStore {
	return &ClickStore{clicks: db.Collection(collection)}
}

// EnsureIndexes creates the indexes that are missing. It can run again.
func (s *ClickStore) EnsureIndexes(ctx context.Context) error {
	_, err := s.clicks.Indexes().CreateMany(ctx, []mongo.IndexModel{
		// The clicks of one link in a time window.
		{Keys: bson.D{{Key: "code", Value: 1}, {Key: "ts", Value: 1}}},
		{
			Keys:    bson.D{{Key: "ts", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(int32(clickTTL / time.Second)),
		},
	})
	if err != nil {
		return fmt.Errorf("mongodb: create click indexes: %w", err)
	}
	return nil
}

// Append stores the batch with one InsertMany. An empty batch sends nothing.
func (s *ClickStore) Append(ctx context.Context, batch []click.Click) error {
	if len(batch) == 0 {
		return nil
	}
	docs := make([]clickDoc, len(batch))
	for i, c := range batch {
		docs[i] = clickDoc{
			Code:      c.Code,
			TS:        c.At,
			IPHash:    c.IPHash,
			UserAgent: c.UserAgent,
			Referer:   c.Referer,
			Country:   c.Country,
		}
	}
	if _, err := s.clicks.InsertMany(ctx, docs); err != nil {
		return fmt.Errorf("mongodb: append %d clicks: %w", len(batch), err)
	}
	return nil
}

// Range returns the clicks of code in [w.From, w.To), the oldest first.
func (s *ClickStore) Range(ctx context.Context, code string, w click.Window) ([]click.Click, error) {
	filter := bson.D{
		{Key: "code", Value: code},
		{Key: "ts", Value: bson.D{{Key: "$gte", Value: w.From}, {Key: "$lt", Value: w.To}}},
	}
	cur, err := s.clicks.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "ts", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("mongodb: find clicks of %q: %w", code, err)
	}
	var docs []clickDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, fmt.Errorf("mongodb: read clicks of %q: %w", code, err)
	}

	out := make([]click.Click, len(docs))
	for i, d := range docs {
		out[i] = click.Click{
			Code:      d.Code,
			At:        d.TS.UTC(),
			IPHash:    d.IPHash,
			UserAgent: d.UserAgent,
			Referer:   d.Referer,
			Country:   d.Country,
		}
	}
	return out, nil
}
