package readonly

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/prog/difftest"
	"github.com/whynpc9/dbark/internal/prog/inventory"
	"github.com/whynpc9/dbark/internal/source"
)

// Session never shares the twin's fixture runner. Every operation uses a
// dedicated connection and a transaction that can only end in rollback.
type Session struct {
	request   Request
	db        *sql.DB
	identity  string
	remaining map[string]int
	begun     bool
}

func connect(cfg config.Source) (*sql.DB, error) {
	dsn, err := cfg.Resolve()
	if err != nil {
		return nil, ErrProtection
	}
	db, err := source.Open(cfg.Kind, dsn, cfg.CAFile)
	if err != nil {
		return nil, ErrProtection
	}
	db.SetMaxIdleConns(0)
	return db, nil
}

func (r Request) session(cfg config.Source) (*Session, error) {
	if r.binding.Kind != cfg.Kind || !slices.Equal(cfg.Schemas, r.schemas) {
		return nil, ErrProtection
	}
	db, err := connect(cfg)
	if err != nil {
		return nil, err
	}
	return &Session{request: r, db: db}, nil
}

// Inspect obtains the physical identity to show the operator. It cannot call
// a routine. Repeat it after confirmation and compare the complete binding.
func (r Request) Inspect(ctx context.Context, cfg config.Source) (Binding, error) {
	s, err := r.session(cfg)
	if err != nil {
		return Binding{}, err
	}
	defer s.Close()
	_, id, err := s.transaction(ctx, nil)
	b := r.binding
	b.IdentityHash = id
	if err != nil {
		return Binding{}, err
	}
	if !b.valid() {
		return Binding{}, ErrProtection
	}
	return b, nil
}

// Open rejects an invalid signature, a self-selected trust root or stale
// inputs before resolving the source credential.
func (r Request) Open(cfg config.Source, keyEnv string, data []byte) (*Session, error) {
	a, err := r.Check(data)
	if err != nil || !a.trusted(keyEnv) {
		return nil, ErrApproval
	}
	s, err := r.session(cfg)
	if err != nil {
		return nil, err
	}
	s.identity = a.IdentityHash
	s.remaining = map[string]int{}
	for _, sum := range r.calls {
		s.remaining[sum] += 2 // the two repetitions of the differential engine
	}
	return s, nil
}

func (s *Session) Close() error { return s.db.Close() }

func (s *Session) Begin(ctx context.Context) error {
	if s.identity == "" || s.begun {
		return ErrApproval
	}
	_, _, err := s.transaction(ctx, nil)
	s.begun = err == nil
	return err
}

func (s *Session) End(ctx context.Context) error {
	if !s.begun {
		return ErrApproval
	}
	s.begun = false
	_, _, err := s.transaction(ctx, nil)
	return err
}

func (s *Session) Run(ctx context.Context, c difftest.Call) (difftest.Outcome, error) {
	sum, err := s.request.callDigest(c)
	if !s.begun || err != nil || s.remaining[sum] <= 0 {
		return difftest.Outcome{}, ErrApproval
	}
	s.remaining[sum]--
	out, _, err := s.transaction(ctx, &c)
	return out, err
}

func begin(ctx context.Context, db *sql.DB, kind string) (*sql.Tx, error) {
	opts := &sql.TxOptions{}
	switch kind {
	case source.Postgres:
		opts.ReadOnly = true
	case source.SQLServer:
		// The first query on this transaction checks database-level READ_ONLY.
	default:
		return nil, ErrProtection
	}
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, ErrProtection
	}
	return tx, nil
}

// Re-read the complete call graph on the transaction that will execute it.
// A timeout during verification is a refusal, never an observed SQL error.
func (s *Session) transaction(ctx context.Context, c *difftest.Call) (out difftest.Outcome, identity string, err error) {
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			out = difftest.Outcome{}
		}
	}()
	op, stop := context.WithTimeout(ctx, 2*difftest.CallTimeout+5*time.Second)
	defer stop()
	r := &s.request
	tx, err := begin(op, s.db, r.binding.Kind)
	if err != nil {
		return out, "", err
	}
	defer func() {
		if tx.Rollback() != nil {
			err = ErrProtection
		}
	}()
	check, cancel := context.WithTimeout(op, difftest.CallTimeout)
	var live graph
	switch r.binding.Kind {
	case source.Postgres:
		var inv inventory.Inventory
		inv, _, identity, err = loadPostgres(check, tx, r.schemas, r.contract.Schema, r.contract.Name)
		if err == nil {
			live, err = closure(inv, r.binding.StableID)
		}
	case source.SQLServer:
		live, identity, err = inspectSQLServer(check, tx, r.schemas, r.binding.StableID)
	}
	cancel()
	if err != nil {
		return out, "", err
	}
	sum, err := live.hash()
	if err != nil || sum != r.binding.ClosureHash || !digest(identity) || s.identity != "" && identity != s.identity {
		return out, "", ErrProtection
	}
	if c == nil {
		return out, identity, nil
	}
	if s.identity == "" {
		return out, "", ErrApproval
	}
	call, done := context.WithTimeout(op, difftest.CallTimeout)
	defer done()
	switch r.binding.Kind {
	case source.Postgres:
		out, err = callPostgres(call, tx, &r.contract, *c)
	case source.SQLServer:
		out, err = callSQLServer(call, tx, &r.contract, *c)
	}
	if err != nil || call.Err() != nil {
		return out, "", ErrProtection
	}
	return out, identity, nil
}
