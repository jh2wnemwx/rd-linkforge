package link

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// dbStore assigns IDs like a database and answers ErrAliasTaken for a code it
// already has. It is safe for concurrent use.
type dbStore struct {
	mu      sync.Mutex
	nextID  uint64
	byCode  map[string]Link
	gotIDs  []uint64 // the ID of every link handed to Create
	creates int
}

func newDBStore(taken ...string) *dbStore {
	s := &dbStore{nextID: 100, byCode: map[string]Link{}}
	for _, code := range taken {
		s.byCode[code] = Link{Code: code}
	}
	return s
}

func (s *dbStore) Create(_ context.Context, l Link) (Link, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.creates++
	s.gotIDs = append(s.gotIDs, l.ID)
	if _, ok := s.byCode[l.Code]; ok {
		return Link{}, fmt.Errorf("db: %w", ErrAliasTaken)
	}
	s.nextID++
	l.ID = s.nextID
	s.byCode[l.Code] = l
	return l, nil
}

func (s *dbStore) ByCode(_ context.Context, code string) (Link, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.byCode[code]
	if !ok {
		return Link{}, ErrNotFound
	}
	return l, nil
}

func (s *dbStore) ListByOwner(context.Context, string, Page) ([]Link, error) { return nil, nil }

func (s *dbStore) Delete(context.Context, uint64) error { return nil }

// seqGenerator hands out the codes it was given, then "gen-1", "gen-2", ...
// It is safe for concurrent use.
type seqGenerator struct {
	mu    sync.Mutex
	codes []string
	n     int
	calls int
	err   error
}

func (g *seqGenerator) Next() (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	if g.err != nil {
		return "", g.err
	}
	if len(g.codes) > 0 {
		code := g.codes[0]
		g.codes = g.codes[1:]
		return code, nil
	}
	g.n++
	return fmt.Sprint("gen-", g.n), nil
}

func generatedService(st *dbStore, g *seqGenerator) *Service {
	return NewService(st, WithCodeGenerator(g))
}

func req(alias string) ShortenRequest {
	return ShortenRequest{Target: "https://example.com", OwnerID: "u1", Alias: alias}
}

func TestShortenWithGeneratorLeavesTheIDToTheStore(t *testing.T) {
	st := newDBStore()
	g := &seqGenerator{codes: []string{"Ab3dE9"}}

	l, err := generatedService(st, g).Shorten(context.Background(), req(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.gotIDs) != 1 || st.gotIDs[0] != 0 {
		t.Errorf("IDs handed to the store = %v, want [0]", st.gotIDs)
	}
	if l.ID != 101 || l.Code != "Ab3dE9" || l.OwnerID != "u1" || l.Target != "https://example.com" {
		t.Errorf("Shorten = %+v, want the store's ID 101 and the generated code", l)
	}
}

func TestShortenWithGeneratorRetriesATakenCode(t *testing.T) {
	st := newDBStore("taken1", "taken2")
	g := &seqGenerator{codes: []string{"taken1", "taken2", "free"}}

	l, err := generatedService(st, g).Shorten(context.Background(), req(""))
	if err != nil || l.Code != "free" {
		t.Fatalf("Shorten = %+v, %v; want the third code", l, err)
	}
	if g.calls != 3 || st.creates != 3 {
		t.Errorf("generator calls %d, store creates %d; want 3 each", g.calls, st.creates)
	}
	if fmt.Sprint(st.gotIDs) != "[0 0 0]" {
		t.Errorf("IDs handed to the store = %v, want 0 on every attempt", st.gotIDs)
	}
}

func TestShortenWithGeneratorGivesUpAfterThreeAttempts(t *testing.T) {
	st := newDBStore("x1", "x2", "x3", "x4")
	g := &seqGenerator{codes: []string{"x1", "x2", "x3", "x4"}}

	_, err := generatedService(st, g).Shorten(context.Background(), req(""))
	if !errors.Is(err, ErrAliasTaken) {
		t.Fatalf("err = %v, want ErrAliasTaken", err)
	}
	var aliasErr *AliasError
	if errors.As(err, &aliasErr) {
		t.Errorf("err = %v is an *AliasError, but no alias was given", err)
	}
	if g.calls != 3 {
		t.Errorf("generator calls = %d, want 3", g.calls)
	}
}

func TestShortenWithGeneratorUsesAGivenAlias(t *testing.T) {
	st := newDBStore()
	g := &seqGenerator{}

	l, err := generatedService(st, g).Shorten(context.Background(), req("my-alias"))
	if err != nil || l.Code != "my-alias" || l.ID != 101 {
		t.Fatalf("Shorten = %+v, %v", l, err)
	}
	if g.calls != 0 {
		t.Errorf("the generator was asked %d times for a given alias", g.calls)
	}
}

func TestShortenWithGeneratorDoesNotRetryATakenAlias(t *testing.T) {
	st := newDBStore("my-alias")
	g := &seqGenerator{}

	_, err := generatedService(st, g).Shorten(context.Background(), req("my-alias"))
	var aliasErr *AliasError
	if !errors.As(err, &aliasErr) || aliasErr.Alias != "my-alias" || !errors.Is(err, ErrAliasTaken) {
		t.Fatalf("err = %v, want *AliasError wrapping ErrAliasTaken", err)
	}
	if st.creates != 1 || g.calls != 0 {
		t.Errorf("store creates %d, generator calls %d; want 1 and 0", st.creates, g.calls)
	}
}

func TestShortenWithGeneratorWrapsItsError(t *testing.T) {
	boom := errors.New("entropy ran out")
	st := newDBStore()

	_, err := generatedService(st, &seqGenerator{err: boom}).Shorten(context.Background(), req(""))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the generator error", err)
	}
	if st.creates != 0 {
		t.Errorf("the store was called %d times after the generator failed", st.creates)
	}
}

func TestShortenWithGeneratorValidatesFirst(t *testing.T) {
	st := newDBStore()
	g := &seqGenerator{}

	_, err := generatedService(st, g).Shorten(context.Background(), ShortenRequest{Target: "ftp://x", OwnerID: "u1"})
	if !errors.Is(err, ErrUnsupportedScheme) || g.calls != 0 || st.creates != 0 {
		t.Errorf("err = %v, generator calls %d, creates %d", err, g.calls, st.creates)
	}
}

func TestShortenWithGeneratorIsSafeForConcurrentUse(t *testing.T) {
	st := newDBStore()
	svc := generatedService(st, &seqGenerator{})

	const n = 50
	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		ids = map[uint64]bool{}
	)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := svc.Shorten(context.Background(), req(""))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids[l.ID] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(ids) != n {
		t.Errorf("%d distinct IDs, want %d", len(ids), n)
	}
}
