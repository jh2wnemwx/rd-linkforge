package link

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jh2wnemwx/rd-linkforge/internal/base62"
)

// maxAttempts is how many codes Shorten tries before it gives up on a store
// that keeps answering ErrAliasTaken.
const maxAttempts = 3

// Service is the Shortener over a Store, with an optional Cache in front of
// it. Resolve, List and Delete may be called from several goroutines at once
// when the Store and the Cache allow it. Shorten may too when a CodeGenerator
// is set, because the ID counter is not used then; without one, Shorten is
// not safe for concurrent use.
type Service struct {
	store  Store
	cache  Cache         // nil means no cache
	codes  CodeGenerator // nil means codes come from the ID counter
	nextID uint64
	clock  func() time.Time
}

var _ Shortener = (*Service)(nil)

type Option func(*Service)

func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		s.clock = now
	}
}

func WithFirstID(id uint64) Option {
	return func(s *Service) {
		if id >= 1 {
			s.nextID = id
		}
	}
}

// WithCache makes Resolve look in c first and fill it after a store hit.
func WithCache(c Cache) Option {
	return func(s *Service) {
		s.cache = c
	}
}

// WithCodeGenerator makes Shorten take generated codes from g, and leave the
// ID to the store: a link is created with ID 0 and the store returns it with
// the ID it assigned.
func WithCodeGenerator(g CodeGenerator) Option {
	return func(s *Service) {
		s.codes = g
	}
}

func NewService(store Store, opts ...Option) *Service {
	s := &Service{
		store:  store,
		nextID: 1,
		clock:  time.Now,
	}

	for _, opt := range opts {
		opt(s)
	}

	return s
}

func (s *Service) Shorten(ctx context.Context, req ShortenRequest) (Link, error) {
	if err := ctx.Err(); err != nil {
		return Link{}, err
	}

	now := s.clock()

	if req.OwnerID == "" {
		return Link{}, ErrEmptyOwner
	}

	id := s.nextID
	if s.codes != nil {
		id = 0 // the store assigns it
	}
	l, err := New(id, req.Target)
	if err != nil {
		return l, err
	}

	if !req.ExpiresAt.IsZero() && !req.ExpiresAt.After(now) {
		return Link{}, ErrInvalidExpiry
	}

	if req.Alias != "" {
		if err := validateAlias(req.Alias); err != nil {
			return Link{}, &AliasError{req.Alias, err}
		}
	}

	l.OwnerID = req.OwnerID
	l.ExpiresAt = req.ExpiresAt
	l.CreatedAt = now.UTC()

	if req.Alias != "" {
		l.Code = req.Alias
		created, err := s.store.Create(ctx, l)
		if errors.Is(err, ErrAliasTaken) {
			return Link{}, &AliasError{req.Alias, err}
		}
		if err != nil {
			return Link{}, fmt.Errorf("unexpected store error: %w", err)
		}
		s.useID()
		return created, nil
	}

	for range maxAttempts {
		code, err := s.nextCode()
		if err != nil {
			return Link{}, err
		}
		l.Code = code

		created, err := s.store.Create(ctx, l)
		if err == nil {
			s.useID()
			return created, nil
		}
		if !errors.Is(err, ErrAliasTaken) {
			return Link{}, fmt.Errorf("unexpected store error: %w", err)
		}
		// Without a generator the code comes from the ID, so a taken code
		// uses up that ID too.
		if s.codes == nil {
			s.nextID++
			l.ID = s.nextID
		}
	}
	return Link{}, fmt.Errorf("no free code after %d attempts: %w", maxAttempts, ErrAliasTaken)
}

// nextCode returns a code from the generator, or else the code of the next ID.
func (s *Service) nextCode() (string, error) {
	if s.codes == nil {
		return base62.EncodeWidth(s.nextID, 6), nil
	}
	code, err := s.codes.Next()
	if err != nil {
		return "", fmt.Errorf("generate code: %w", err)
	}
	return code, nil
}

// useID moves the ID counter on after an ID was used. With a generator the
// store assigns IDs, and the counter is not touched, so that Shorten stays
// safe for concurrent use.
func (s *Service) useID() {
	if s.codes == nil {
		s.nextID++
	}
}

func validateAlias(s string) error {
	if len(s) < 3 || len(s) > 32 {
		return ErrInvalidAlias
	}

	for _, v := range s {
		isLower := 'a' <= v && v <= 'z'
		isUpper := 'A' <= v && v <= 'Z'
		isDigit := '0' <= v && v <= '9'
		isSpecial := v == '-' || v == '_'

		if !isLower && !isUpper && !isDigit && !isSpecial {
			return ErrInvalidAlias
		}
	}

	if slices.Contains([]string{
		"api",
		"ws",
		"healthz",
		"readyz",
		"metrics",
		"admin",
	}, strings.ToLower(s)) {
		return ErrReservedAlias
	}

	return nil
}

func (s *Service) Resolve(ctx context.Context, code string) (Link, error) {
	if err := ctx.Err(); err != nil {
		return Link{}, err
	}

	now := s.clock()
	l, err := s.lookup(ctx, code)
	if err != nil {
		return Link{}, fmt.Errorf("failed to resolve %q:, %w", code, err)
	}

	// A cached link is checked too, so it still expires.
	if !l.ExpiresAt.IsZero() && !l.ExpiresAt.After(now) {
		return Link{}, ErrExpired
	}

	return l, nil
}

func (s *Service) List(ctx context.Context, ownerID string, page Page) ([]Link, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if ownerID == "" {
		return nil, ErrEmptyOwner
	}

	return s.store.ListByOwner(ctx, ownerID, page.Normalize())
}

func (s *Service) Delete(ctx context.Context, ownerID string, code string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if ownerID == "" {
		return ErrEmptyOwner
	}

	l, err := s.store.ByCode(ctx, code)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return err
		} else {
			return fmt.Errorf("unexpected store error: %w", err)
		}
	}

	if l.OwnerID != ownerID {
		return ErrForbidden
	}

	if err := s.store.Delete(ctx, l.ID); err != nil {
		return err
	}

	if s.cache != nil {
		s.cache.Delete(code)
	}

	return nil
}

// lookup returns the link for code from the cache, or else from the store,
// caching it on a store hit. A store error is returned and nothing is cached.
func (s *Service) lookup(ctx context.Context, code string) (Link, error) {
	if s.cache == nil {
		return s.store.ByCode(ctx, code)
	}

	if l, ok := s.cache.Get(code); ok {
		return l, nil
	}

	l, err := s.store.ByCode(ctx, code)
	if err != nil {
		return Link{}, err
	}
	s.cache.Put(code, l)
	return l, nil
}
