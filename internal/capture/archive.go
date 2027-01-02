package capture

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/profile"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/value"
)

const (
	complete   = "full"
	tablesOnly = "table_spool"
)

// Archive is covered by the operator's capture approval. The root covers
// the encrypted start and every table index, including its data file refs.
type Archive struct {
	ID     string `json:"package_id"`
	Mode   string `json:"mode"`
	Folder string `json:"spool_id,omitempty"`
	Root   string `json:"index_hash"`
}

func isHex(s string, n int) bool {
	if len(s) != n || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (a Archive) valid(needsSpool bool) bool {
	return isHex(a.ID, 32) && isHex(a.Root, 64) &&
		(a.Mode == complete && a.Folder == "" || a.Mode == tablesOnly && needsSpool && isHex(a.Folder, 64))
}

type startFile struct {
	Version int      `json:"format_version"`
	ID      string   `json:"package_id"`
	Mode    string   `json:"mode"`
	Folder  string   `json:"spool_id,omitempty"`
	Base    Manifest `json:"initial_capture"`
}

type fileIndex struct {
	Start  spool.Ref   `json:"start"`
	Tables []spool.Ref `json:"table_files"`
}

type sealedPackage struct {
	Version  int       `json:"format_version"`
	Writer   string    `json:"writer"`
	SealedAt time.Time `json:"sealed_at"`
	Plan     plan.Plan `json:"plan"`
	Capture  Manifest  `json:"capture"`
	Index    fileIndex `json:"index"`
	Rows     int64     `json:"rows"`
}

type tableIndex struct {
	StartHash string            `json:"start_sha256"`
	Contract  string            `json:"column_contract_hash"`
	Table     Table             `json:"table"`
	Data      []spool.Ref       `json:"data_files"`
	Proof     multiset.Evidence `json:"independent_source_scan"`
}

type archiveReader struct {
	path      string
	approved  string
	store     *spool.Store
	refs      []spool.Ref
	tables    map[string]tableIndex
	positions map[string]int
}

func newArchive(s *spool.Store) *archiveReader {
	return &archiveReader{store: s, tables: make(map[string]tableIndex), positions: make(map[string]int)}
}

func (r *Reader) offline() bool { return r.archive != nil && r.db == nil }

func (m Manifest) Offline() bool { return m.Archive != nil && m.Archive.Mode == complete }

func (m Manifest) PackageHash() string {
	if m.Archive == nil {
		return ""
	}
	return m.Archive.Root
}

func (t tableIndex) block(r *Reader, o plan.Entry, n int) spool.Block {
	target := int64(r.Plan.Chunking.TargetRows)
	rows := min(target, t.Table.Rows-int64(n)*target)
	return spool.Block{Format: spool.Version, Encoding: EncodingFor(r.Plan.Rules), Table: o.StableID, Contract: t.Contract, Number: n, Rows: rows, Columns: len(o.Columns)}
}

func blockCount(rows int64, target int) int64 {
	if rows == 0 {
		return 1
	}
	return 1 + (rows-1)/int64(target)
}

func dataName(id string, n int) string { return fmt.Sprintf("%s-%08d.data", id, n) }
func tableName(id string) string       { return id + ".table" }

func contract(o plan.Entry) (string, error) {
	return artifact.Hash([]any{o.StableID, o.Columns, o.Mappings})
}

func (a *archiveReader) add(r *Reader, o plan.Entry, t tableIndex, ref spool.Ref, start string) error {
	hash, err := contract(o)
	if err != nil || ref.Name != tableName(o.StableID) || t.StartHash != start ||
		t.Contract != hash || t.Table.ID != o.StableID || t.Proof.ExactCount != t.Table.Rows ||
		t.Proof.Scanned != t.Table.Rows || !isHex(t.Proof.Digest, 64) ||
		int64(len(t.Data)) != blockCount(t.Table.Rows, r.Plan.Chunking.TargetRows) ||
		o.Direct == nil && len(t.Table.Chunks) != len(t.Data) {
		return artifact.ErrInvalid
	}
	if _, ok := a.tables[o.StableID]; ok {
		return artifact.ErrInvalid
	}
	for n, file := range t.Data {
		if file.Name != dataName(o.StableID, n) {
			return artifact.ErrInvalid
		}
		if o.Direct == nil {
			a.positions[t.Table.Chunks[n].ID] = n
		}
	}
	a.tables[o.StableID] = t
	a.refs = append(a.refs, ref)
	a.refs = append(a.refs, t.Data...)
	return nil
}

// CheckInput also prevents internal callers from accidentally substituting
// a live connection or another archive with the same source epoch.
func (r *Reader) CheckInput(m Manifest, runDir string) error {
	if (r.archive != nil) != (m.Archive != nil) || r.offline() != m.Offline() {
		return artifact.ErrInvalid
	}
	if r.archive != nil {
		hash, err := m.Hash()
		if err != nil || hash != r.archive.approved || !SeparatePaths(r.archive.path, runDir) {
			return artifact.ErrInvalid
		}
	}
	return r.CheckEpoch(m.Epoch)
}

// scan consumes the approved files only. Rechecking the encrypted byte
// digest after the footer, before a receipt, also protects a long import
// against file replacement after the initial preflight.
func (a *archiveReader) scan(ctx context.Context, r *Reader, o plan.Entry, c Chunk, observed []Domain, visit func(int64, decoded) error) error {
	t, ok := a.tables[o.StableID]
	if !ok {
		return artifact.ErrInvalid
	}
	first, end := 0, len(t.Data)
	if c.ID != "" {
		pos, ok := a.positions[c.ID]
		if !ok || pos >= len(t.Table.Chunks) {
			return artifact.ErrInvalid
		}
		want := t.Table.Chunks[pos]
		if want.ID != c.ID || want.Rows != c.Rows || want.Digest != c.Digest {
			return artifact.ErrInvalid
		}
		first, end = pos, pos+1
	} else if c != (Chunk{}) {
		return artifact.ErrInvalid
	}
	pk := primaryIndex(o)
	if pk < 0 && !o.Spool && o.Direct == nil {
		return artifact.ErrInvalid
	}
	var previous int64
	seen := false
	for n := first; n < end; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref := t.Data[n]
		block := t.block(r, o, n)
		d := newDigest(o.StableID)
		meter := r.transactions(o, false)
		actual, err := a.store.Read(ref.Name, func(in io.Reader) error {
			maxFrame := min(r.Limits.MemoryBudgetBytes/int64(r.Limits.Workers), r.Profile.Profile.Capabilities["max_verified_row_bytes"].VerifiedBytes+int64(16*len(o.Columns)))
			return block.Decode(in, maxFrame, r.Limits.MaxValueBytes, func(values []any) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if d.rows%128 == 0 {
					if err := r.checkMemory(); err != nil {
						return err
					}
				}
				row, err := r.validateRow(o, values, observed, true)
				if err != nil {
					return err
				}
				var key int64
				if pk >= 0 {
					var ok bool
					key, ok = row.original[pk].(int64)
					bounds := t.Table.Chunks[n]
					if !ok || seen && key <= previous || bounds.After != nil && key <= *bounds.After || bounds.Through != nil && key > *bounds.Through {
						return artifact.ErrInvalid
					}
					previous, seen = key, true
				}
				if err := d.add(row.original); err != nil {
					return err
				}
				if err := meter.add(row); err != nil {
					return err
				}
				return visit(key, row)
			})
		})
		if err != nil {
			return err
		}
		if actual != ref || d.rows != block.Rows {
			return artifact.ErrInvalid
		}
		if o.Direct == nil {
			want := t.Table.Chunks[n]
			if d.sum() != want.Digest || d.rows != want.Rows || want.Through != nil && *want.Through != previous {
				return artifact.ErrInvalid
			}
		}
	}
	return nil
}

func (a *archiveReader) validateTable(ctx context.Context, src *Reader, o plan.Entry) error {
	// Re-run the source-domain checks on the encoded originals and compare
	// the projected multiset to the independent scan made during the epoch.
	r := *src
	r.db = nil
	r.archive = a
	enc, err := value.NewVersion(r.Plan.CanonicalVersion(), o.StableID, r.Plan.Rules, o.Columns)
	if err != nil {
		return err
	}
	root, err := multiset.OpenSpool(r.SpoolDir)
	if err != nil {
		return err
	}
	defer root.Close()
	t := a.tables[o.StableID]
	left, same, err := r.MeasureSource(ctx, root, enc, o, t.Table)
	if err != nil {
		return err
	}
	if !same || left.Evidence != t.Proof {
		return artifact.ErrInvalid
	}
	return nil
}

func (r *Reader) recheckArchive(ctx context.Context) error {
	if r.archive != nil {
		return r.archive.store.Check(ctx, r.archive.refs)
	}
	return nil
}

// A run, its temporary sort files and the optional external envelope must
// never become extra entries in an otherwise valid package.
func SeparatePaths(dir string, others ...string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for _, name := range others {
		if name == "" {
			continue
		}
		path, err := filepath.Abs(name)
		if err != nil {
			return false
		}
		rel, err := filepath.Rel(abs, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return false
		}
	}
	return true
}

// OpenPackage performs the complete preflight without resolving a source
// credential. No destination connection is required until this succeeds.
func OpenPackage(ctx context.Context, c config.Config, path, approved, captureHash string) (*Reader, Manifest, error) {
	return openArchive(ctx, c, path, complete, approved, &captureHash)
}

// AttachSpools pins the separately sealed heap data. Keyed tables and the
// final independent verification still use the live frozen source.
func (r *Reader) AttachSpools(ctx context.Context, c config.Config, m Manifest) error {
	if m.Archive == nil {
		return nil
	}
	if m.Archive.Mode != tablesOnly || !m.Archive.valid(true) || r.archive != nil {
		return artifact.ErrInvalid
	}
	expected, err := m.Hash()
	if err != nil {
		return err
	}
	path := filepath.Join(c.Security.SpoolDir, "tables-"+m.Archive.Folder)
	src, _, err := openArchive(ctx, c, path, tablesOnly, r.Plan.PlanHash, &expected)
	if err != nil {
		return err
	}
	r.archive = src.archive
	// Keep the reservation for live source scans and target verification.
	r.Limits.TempDiskBudgetBytes = src.Limits.TempDiskBudgetBytes
	return nil
}

// Only export recovery can derive the hash from the verified package.
// Import and resume always supply an independent approval, even if empty.
func openArchive(ctx context.Context, c config.Config, path, mode, approved string, expected *string) (*Reader, Manifest, error) {
	if !SeparatePaths(path, c.Security.SpoolDir) {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	// A live table spool can be invalidated even after sealing. Report
	// that break before the strict file inventory rejects its marker.
	if mode == tablesOnly {
		if err := checkContinuity(path); err != nil {
			return nil, Manifest{}, err
		}
	}
	s, err := spool.Open(path, c.Security.EncryptionKeyEnv, false, spoolLimits(c.Limits))
	if err != nil {
		return nil, Manifest{}, err
	}
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	var sealed sealedPackage
	last, err := s.ReadJSON(spool.Manifest, &sealed)
	if err != nil {
		return nil, Manifest{}, err
	}
	m := sealed.Capture
	m.sealedAt = sealed.SealedAt
	hash, err := m.Hash()
	if err != nil || expected != nil && hash != *expected || sealed.Version != spool.Version || sealed.Writer == "" || m.Archive == nil ||
		m.Archive.ID != s.ID || m.Archive.Mode != mode || sealed.SealedAt.After(time.Now()) {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	p, err := sealed.Plan.Embedded(approved)
	if err == nil && p.Chunking.MaxBytes > 0 && p.Chunking.MaxBytes != c.Limits.ChunkMaxBytes {
		return nil, Manifest{}, ErrChunkLimit
	}
	if err != nil || p.Unlock(c.Security.EncryptionKeyEnv) != nil || m.Validate(p) != nil || !p.MatchesConfig(c) {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	if sum, err := artifact.Hash(sealed.Index); err != nil || sum != m.Archive.Root {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	ep := m.Epoch
	sum, err := checkEvidence(ep.Evidence, p, sealed.SealedAt)
	if err != nil || sum != ep.EvidenceHash || !ep.Audit.covers(ep.Evidence, sealed.SealedAt) ||
		!isHex(ep.SourceIdentity, 64) || !isHex(ep.DriverSHA256, 64) {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	report, err := profile.Read(c.Target.ProfileFile)
	if err != nil || report.Profile.ID != p.Target.ProfileID {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	a := newArchive(s)
	a.path, a.approved = path, hash
	r := &Reader{archive: a, Plan: p, Profile: report, Epoch: ep, Limits: c.Limits, SpoolDir: c.Security.SpoolDir}
	if err := r.admit(); err != nil {
		return nil, Manifest{}, err
	}
	// The package remains on disk throughout preflight, load and verify.
	// spool.Open already checked its size against the original budget.
	r.Limits.TempDiskBudgetBytes -= s.Used()
	var start startFile
	initial, err := s.ReadJSON(spool.Start, &start)
	if err != nil {
		return nil, Manifest{}, err
	}
	if initial != sealed.Index.Start || !start.matches(p, s.ID, mode, m.Archive.Folder) {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	if err := r.CheckEpoch(start.Base.Epoch); err != nil {
		return nil, Manifest{}, err
	}
	a.refs = []spool.Ref{initial, last}
	count := 0
	var total int64
	base := m
	base.Archive = nil
	base.Tables = slices.Clone(m.Tables)
	tables := p.Tables()
	for i, o := range tables {
		if mode == tablesOnly && !o.Spool {
			continue
		}
		if count >= len(sealed.Index.Tables) {
			return nil, Manifest{}, artifact.ErrInvalid
		}
		var t tableIndex
		ref, err := s.ReadJSON(tableName(o.StableID), &t)
		if err != nil {
			return nil, Manifest{}, err
		}
		if ref != sealed.Index.Tables[count] || !equalTable(t.Table, m.Tables[i]) ||
			a.add(r, o, t, ref, initial.SHA256) != nil || t.Table.Rows > math.MaxInt64-total {
			return nil, Manifest{}, artifact.ErrInvalid
		}
		if o.Spool {
			base.Tables[i].Chunks = nil
		}
		total += t.Table.Rows
		count++
	}
	baseHash, err := base.Hash()
	startHash, e := start.Base.Hash()
	if err != nil || e != nil || baseHash != startHash || count != len(sealed.Index.Tables) || total != sealed.Rows {
		return nil, Manifest{}, artifact.ErrInvalid
	}
	if err := r.recheckArchive(ctx); err != nil {
		return nil, Manifest{}, err
	}
	for _, o := range tables {
		if mode == complete || o.Spool {
			if err := a.validateTable(ctx, r, o); err != nil {
				return nil, Manifest{}, err
			}
		}
	}
	ok = true
	return r, m, nil
}

func (f startFile) matches(p plan.Plan, id, mode, folder string) bool {
	return f.Version == spool.Version && f.ID == id && f.Mode == mode && f.Folder == folder &&
		f.Base.validate(p, true) == nil
}

func equalTable(t, u Table) bool {
	a, e := artifact.Hash(t)
	b, f := artifact.Hash(u)
	return e == nil && f == nil && a == b
}
