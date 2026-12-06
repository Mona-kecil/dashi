package auth

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/MoeForge/moego/json"
	"go.etcd.io/bbolt"
)

var quotaSamplesBucket = []byte("quota_samples")

// quotaHistoryDB keeps samples in their own bbolt file, keyed by time so that a
// range read or a retention prune is one cursor walk. kv.db has no prefix or
// range listing, so it cannot serve this.
type quotaHistoryDB struct {
	db *bbolt.DB
}

func openQuotaHistoryDB(path string) (*quotaHistoryDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create quota history directory: %w", err)
	}
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open quota history store: %w", err)
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		_, errBucket := tx.CreateBucketIfNotExists(quotaSamplesBucket)
		return errBucket
	})
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("prepare quota history store: %w", err)
	}
	return &quotaHistoryDB{db: db}, nil
}

func (s *quotaHistoryDB) Close() error {
	return s.db.Close()
}

// quotaSampleKey sorts by time, then account and window, and is unique per sample.
func quotaSampleKey(sample QuotaSample) []byte {
	key := make([]byte, 8, 8+len(sample.AccountID)+len(sample.Window)+2)
	binary.BigEndian.PutUint64(key, uint64(sample.At.UnixNano()))
	key = append(key, 0)
	key = append(key, sample.AccountID...)
	key = append(key, 0)
	return append(key, sample.Window...)
}

func quotaTimePrefix(t time.Time) []byte {
	prefix := make([]byte, 8)
	binary.BigEndian.PutUint64(prefix, uint64(t.UnixNano()))
	return prefix
}

// Append stores samples in one transaction.
func (s *quotaHistoryDB) Append(samples []QuotaSample) error {
	if len(samples) == 0 {
		return nil
	}
	return s.db.Update(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(quotaSamplesBucket)
		for _, sample := range samples {
			value, err := json.Marshal(sample)
			if err != nil {
				return err
			}
			if err = bucket.Put(quotaSampleKey(sample), value); err != nil {
				return err
			}
		}
		return nil
	})
}

// Since returns samples at or after since, oldest first.
func (s *quotaHistoryDB) Since(since time.Time) ([]QuotaSample, error) {
	var samples []QuotaSample
	err := s.db.View(func(tx *bbolt.Tx) error {
		cursor := tx.Bucket(quotaSamplesBucket).Cursor()
		for k, v := cursor.Seek(quotaTimePrefix(since)); k != nil; k, v = cursor.Next() {
			var sample QuotaSample
			if json.Unmarshal(v, &sample) != nil {
				continue
			}
			samples = append(samples, sample)
		}
		return nil
	})
	return samples, err
}

// Prune deletes samples older than before and reports how many it removed.
func (s *quotaHistoryDB) Prune(before time.Time) (int, error) {
	cutoff := quotaTimePrefix(before)
	removed := 0
	err := s.db.Update(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket(quotaSamplesBucket)
		var stale [][]byte
		cursor := bucket.Cursor()
		for k, _ := cursor.First(); k != nil && bytes.Compare(k[:8], cutoff) < 0; k, _ = cursor.Next() {
			stale = append(stale, bytes.Clone(k))
		}
		for _, key := range stale {
			if err := bucket.Delete(key); err != nil {
				return err
			}
		}
		removed = len(stale)
		return nil
	})
	return removed, err
}
