package capture

import (
	"context"
	"io"
	"iter"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/whynpc9/dbark/internal/artifact"
	"github.com/whynpc9/dbark/internal/config"
	"github.com/whynpc9/dbark/internal/multiset"
	"github.com/whynpc9/dbark/internal/plan"
	"github.com/whynpc9/dbark/internal/spool"
	"github.com/whynpc9/dbark/internal/value"
)

// HasSeal only selects the read-only recovery path. The reader must still
// authenticate the whole package, and a writer refuses any existing seal.
func HasSeal(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, spool.Manifest))
	return !os.IsNotExist(err)
}

func tableSpool(c config.Config, p plan.Plan, out string) (dir, folder string, err error) {
	if !slices.ContainsFunc(p.Tables(), func(o plan.Entry) bool { return o.Spool }) {
		return "", "", nil
	}
	abs, err := filepath.Abs(out)
	if err != nil || out == "" {
		return "", "", artifact.ErrInvalid
	}
	folder = artifact.SHA256([]byte(abs))
	return filepath.Join(c.Security.SpoolDir, "tables-"+folder), folder, nil
}

// HasSealedSpool selects recovery only for a plan with spooled tables
// and a seal at the location derived from this exact output path.
func HasSealedSpool(c config.Config, p plan.Plan, out string) bool {
	dir, _, err := tableSpool(c, p, out)
	return err == nil && dir != "" && HasSeal(dir)
}

// RecoverPackage returns the original approval without opening a live
// source or handing an unapproved reader to the load path.
func RecoverPackage(ctx context.Context, c config.Config, p plan.Plan, dir, proof string) (Manifest, error) {
	src, m, err := openArchive(ctx, c, dir, complete, p.PlanHash, nil)
	if err != nil {
		return Manifest{}, err
	}
	defer src.Close()
	_, sum, err := evidenceAt(proof, p, m.sealedAt)
	if err != nil || sum != m.Epoch.EvidenceHash {
		return Manifest{}, artifact.ErrInvalid
	}
	return m, nil
}

// Export opens the live source only after identifying the export being
// resumed. A standalone capture may itself have an interrupted table spool.
func Export(ctx context.Context, c config.Config, p plan.Plan, proof, dir, out string) (Manifest, error) {
	mode, folder := complete, ""
	if dir == "" {
		var err error
		dir, folder, err = tableSpool(c, p, out)
		if err != nil {
			return Manifest{}, err
		}
		mode = tablesOnly
	}
	if dir != "" && (p.FormatVersion < plan.PackageVersion || !SeparatePaths(dir, c.Security.SpoolDir, out)) {
		return Manifest{}, artifact.ErrInvalid
	}
	if dir == "" {
		r, err := Open(ctx, c, p, proof)
		if err != nil {
			return Manifest{}, err
		}
		defer r.Close()
		return r.Capture(ctx)
	}
	if mode == tablesOnly && HasSeal(dir) {
		// A sealed heap still depends on the live epoch for keyed tables
		// and verification. Authenticate the spool and its output binding
		// before any live check can record an interruption against it.
		src, m, err := openArchive(ctx, c, dir, mode, p.PlanHash, nil)
		if err != nil {
			return Manifest{}, err
		}
		defer src.Close()
		if m.Archive.Folder != folder {
			return Manifest{}, artifact.ErrInvalid
		}
		live, err := openLive(ctx, c, p, proof, dir, &m.Epoch)
		if err != nil {
			return Manifest{}, err
		}
		defer live.Close()
		// Another recovery may have observed a break during live discovery.
		if err := checkContinuity(dir); err != nil {
			return Manifest{}, err
		}
		return m, nil
	}
	// Never fall back to writing if a seal disappeared while checking
	// the live source for an already published capture.
	if out != "" {
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			return Manifest{}, artifact.ErrInvalid
		}
	}
	// Report an existing interruption before the strict package inventory
	// rejects its marker as a non-package file. TrackSource checks again
	// under the writer lock.
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		if err := checkContinuity(dir); err != nil {
			return Manifest{}, err
		}
	}
	limits := spoolLimits(c.Limits)
	s, err := spool.Open(dir, c.Security.EncryptionKeyEnv, true, limits)
	if err != nil {
		return Manifest{}, err
	}
	defer s.Close()
	// Authenticate the start and bind it to this plan and output before
	// any live check can record a break. Keep the same lock through seal.
	var begin startFile
	var first spool.Ref
	var approved *Epoch
	if s.Has(spool.Start) {
		first, err = s.ReadJSON(spool.Start, &begin)
		if err != nil {
			return Manifest{}, err
		}
		if !begin.matches(p, s.ID, mode, folder) {
			return Manifest{}, artifact.ErrInvalid
		}
		approved = &begin.Base.Epoch
	}
	r, err := openLive(ctx, c, p, proof, dir, approved)
	if err != nil {
		return Manifest{}, err
	}
	defer r.Close()
	if approved == nil {
		if err := r.TrackSource(dir); err != nil {
			return Manifest{}, err
		}
		begin = startFile{Version: spool.Version, ID: s.ID, Mode: mode, Folder: folder}
		initial := *r
		initial.Limits.TempDiskBudgetBytes -= s.Used()
		begin.Base, err = initial.initial(ctx)
		if err != nil {
			return Manifest{}, err
		}
	}
	if err := checkPackageFiles(p.Tables(), begin.Base.Tables, mode, p.Chunking.TargetRows, limits.MaxFiles()); err != nil {
		return Manifest{}, err
	}
	if approved == nil {
		first, err = s.WriteJSON(spool.Start, begin)
		if err != nil {
			return Manifest{}, err
		}
	}
	return r.sealExport(ctx, c, s, begin, first)
}

// Count the final inventory before publishing start or resuming any table.
// Reused blocks occupy their original slots and empty tables have one block.
func checkPackageFiles(entries []plan.Entry, tables []Table, mode string, target int, files int64) error {
	if len(entries) != len(tables) || target < 1 {
		return artifact.ErrInvalid
	}
	if files < 2 {
		return spool.ErrLimit
	}
	left := files - 2 // start and manifest
	for i, o := range entries {
		if mode == tablesOnly && !o.Spool {
			continue
		}
		blocks := blockCount(tables[i].Rows, target)
		if blocks > maxFile/chunkBytes || blocks >= left {
			return spool.ErrLimit
		}
		left -= blocks + 1 // data and the table index
	}
	return nil
}

func (r *Reader) sealExport(ctx context.Context, c config.Config, s *spool.Store, begin startFile, first spool.Ref) (Manifest, error) {
	index := fileIndex{Start: first, Tables: []spool.Ref{}}
	refs := []spool.Ref{first}
	m := begin.Base
	m.Tables = slices.Clone(m.Tables)
	var rows int64
	for i, o := range r.Plan.Tables() {
		if begin.Mode == tablesOnly && !o.Spool {
			continue
		}
		if err := r.CheckSource(ctx); err != nil {
			return Manifest{}, err
		}
		record, ref, err := r.exportTable(ctx, s, first, o, m.Tables[i])
		if err != nil {
			return Manifest{}, err
		}
		m.Tables[i] = record.Table
		if record.Table.Rows > math.MaxInt64-rows {
			return Manifest{}, ErrLimit
		}
		rows += record.Table.Rows
		index.Tables = append(index.Tables, ref)
		refs = append(refs, ref)
		refs = append(refs, record.Data...)
	}
	if len(m.Views) > 0 {
		// The independent view scans share the scratch budget with all
		// completed table files, including those reused after interruption.
		reader := *r
		reader.Limits.TempDiskBudgetBytes -= s.Used()
		for i, o := range reader.Plan.Views() {
			same, _, err := reader.CheckView(ctx, o, m.Views[i])
			if err != nil {
				return Manifest{}, err
			}
			if !same {
				return Manifest{}, artifact.ErrInvalid
			}
		}
	}
	root, err := artifact.Hash(index)
	if err != nil {
		return Manifest{}, err
	}
	m.Archive = &Archive{ID: s.ID, Mode: begin.Mode, Folder: begin.Folder, Root: root}
	if err := m.Validate(r.Plan); err != nil {
		return Manifest{}, err
	}
	sealed := sealedPackage{Version: spool.Version, Writer: "dbark/" + runtime.Version(), SealedAt: time.Now().UTC(), Plan: r.Plan, Capture: m, Index: index, Rows: rows}
	_, err = s.Seal(ctx, refs, sealed, func() error {
		if err := r.Recheck(ctx, c); err != nil {
			return err
		}
		return ctx.Err()
	})
	if err != nil {
		return Manifest{}, err
	}
	sealCheckpoint()
	m.sealedAt = sealed.SealedAt
	return m, nil
}

// A table marker is published only after the live independent scan, then
// a read through the actual import decoder. Completed markers are checked
// again on resume. A damaged completed file is never replaced from SQL.
func (r *Reader) exportTable(ctx context.Context, s *spool.Store, first spool.Ref, o plan.Entry, base Table) (tableIndex, spool.Ref, error) {
	var t tableIndex
	var ref spool.Ref
	var err error
	name := tableName(o.StableID)
	exists := s.Has(name)
	if exists {
		ref, err = s.ReadJSON(name, &t)
		if err != nil {
			return t, ref, err
		}
		original := t.Table
		if o.Spool {
			original.Chunks = nil
		}
		if !equalTable(original, base) {
			return t, ref, artifact.ErrInvalid
		}
	} else {
		ref.Name = name
		t = tableIndex{StartHash: first.SHA256, Table: base}
		t.Contract, err = contract(o)
		if err != nil {
			return t, ref, err
		}
		if err := r.exportBlocks(ctx, s, o, &t); err != nil {
			return t, ref, err
		}
	}
	// Reserve the durable bytes while external sorting can spill to disk.
	reader := *r
	reader.Limits.TempDiskBudgetBytes -= s.Used()
	enc, err := value.NewVersion(r.Plan.CanonicalVersion(), o.StableID, r.Plan.Rules, o.Columns)
	if err != nil {
		return t, ref, err
	}
	scratch, err := multiset.OpenSpool(r.SpoolDir)
	if err != nil {
		return t, ref, err
	}
	defer scratch.Close()
	scan, same, err := reader.MeasureSource(ctx, scratch, enc, o, t.Table)
	if err != nil {
		return t, ref, err
	}
	if !same || scan.Scanned != base.Rows || scan.ExactCount != base.Rows || exists && t.Proof != scan.Evidence {
		return t, ref, artifact.ErrInvalid
	}
	t.Proof = scan.Evidence
	a := newArchive(s)
	if err := a.add(&reader, o, t, ref, first.SHA256); err != nil {
		return t, ref, err
	}
	if err := a.validateTable(ctx, &reader, o); err != nil {
		return t, ref, err
	}
	if !exists {
		ref, err = s.WriteJSON(name, t)
	}
	return t, ref, err
}

// A heap is read from a single cursor through EOF. The pull adapter only
// suspends it to finish one file, never to persist a source position.
func (r *Reader) heapRows(ctx context.Context, o plan.Entry, t Table) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		meter := r.transactions(o, true)
		err := r.scanHeap(ctx, transferRows, o, t, domains(o), func(d decoded) error {
			if err := meter.add(d); err != nil {
				return err
			}
			if !yield(d.original, nil) {
				return context.Canceled
			}
			return nil
		})
		if err != nil {
			yield(nil, err)
		}
	}
}

func (r *Reader) exportBlocks(ctx context.Context, s *spool.Store, o plan.Entry, t *tableIndex) error {
	count := blockCount(t.Table.Rows, r.Plan.Chunking.TargetRows)
	heap := o.Spool || o.Direct != nil
	var next func() (Row, error, bool)
	if heap {
		var stop func()
		next, stop = iter.Pull2(r.heapRows(ctx, o, t.Table))
		defer stop()
	}
	for n := 0; n < int(count); n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		block := t.block(r, o, n)
		name := dataName(o.StableID, n)
		// A heap retains a single cursor. Reused files need no cursor.
		// Neither path pins a fresh source session for every block.
		if heap || s.Has(name) {
			if err := r.CheckSource(ctx); err != nil {
				return err
			}
		}
		if !heap && s.Has(name) {
			// Reuse only under the authenticated start epoch. Readback
			// below checks the exact range, order and original digest.
			ref, err := s.Read(name, func(in io.Reader) error { _, err := io.Copy(io.Discard, in); return err })
			if err != nil {
				return err
			}
			t.Data = append(t.Data, ref)
			continue
		}
		var d digest
		if o.Spool {
			d = newDigest(o.StableID)
		}
		ref, err := s.Write(name, heap, func(dst io.Writer) error {
			return block.Encode(dst, func(add func([]any) error) error {
				if !heap {
					return r.transferScan(ctx, o, t.Table, t.Table.Chunks[n], func(row decoded) error {
						return add(row.original)
					})
				}
				for i := int64(0); i < block.Rows; i++ {
					row, err, ok := next()
					if err != nil {
						return err
					}
					if !ok {
						return r.invalidate(artifact.ErrInvalid)
					}
					if o.Spool {
						if err := d.add(row); err != nil {
							return err
						}
					}
					if err := add(row); err != nil {
						return err
					}
				}
				if n == int(count)-1 {
					_, err, ok := next()
					if err != nil {
						return err
					}
					if ok {
						return r.invalidate(artifact.ErrInvalid)
					}
				}
				return nil
			})
		})
		if err != nil {
			return err
		}
		if o.Spool {
			c := Chunk{Rows: d.rows, Digest: d.sum()}
			c.ID, err = chunkID(o.StableID, n, c)
			if err != nil {
				return err
			}
			t.Table.Chunks = append(t.Table.Chunks, c)
		}
		t.Data = append(t.Data, ref)
		if block.Rows > 0 {
			exportCheckpoint(heap)
		}
	}
	return nil
}
