package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// sealedPrefix marks an encrypted value. Anything without it is plain text
// written by a release that did not encrypt yet.
const sealedPrefix = "enc:v1:"

var errSealed = errors.New("store: value cannot be decrypted (was TIDYDAV_SECRET_KEY changed?)")

// sealer encrypts the credentials of other systems (DAV and source passwords,
// Gotify tokens) before they reach the database file, so a copy of it — a backup,
// say — does not hand them out. It uses AES-256-GCM with a key derived from
// TIDYDAV_SECRET_KEY.
type sealer struct{ aead cipher.AEAD }

func newSealer(secretKey string) (*sealer, error) {
	if secretKey == "" {
		return nil, errors.New("store: secret key is required")
	}
	key, err := hkdf.Key(sha256.New, []byte(secretKey), nil, "tidydav stored credentials v1", 32)
	if err != nil {
		return nil, fmt.Errorf("derive credential key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("init cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("init gcm: %w", err)
	}
	return &sealer{aead: aead}, nil
}

// seal encrypts plain. The empty string stays empty: it means "no password".
func (s *sealer) seal(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("seal: %w", err)
	}
	return sealedPrefix + base64.RawStdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s *sealer) open(value string) (string, error) {
	enc, ok := strings.CutPrefix(value, sealedPrefix)
	if !ok {
		return value, nil
	}
	raw, err := base64.RawStdEncoding.DecodeString(enc)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return "", errSealed
	}
	n := s.aead.NonceSize()
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", errSealed
	}
	return string(plain), nil
}

// openOrEmpty decrypts value. An undecryptable one reads as "not set": failing
// the whole row would lock the owner out of the page on which the password can
// be entered again. encryptStored reports the situation at start-up.
func (s *Store) openOrEmpty(value string) string {
	plain, err := s.seal.open(value)
	if err != nil {
		return ""
	}
	return plain
}

// gotifyTokenKey is the one secret inside a feed's notifications JSON.
const gotifyTokenKey = "gotifyToken"

// mapGotifyToken applies fn to the Gotify token of a notifications document and
// leaves everything else, including a document without a token, as it is.
func mapGotifyToken(raw json.RawMessage, fn func(string) (string, error)) (json.RawMessage, error) {
	var doc map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return raw, nil
	}
	var token string
	if json.Unmarshal(doc[gotifyTokenKey], &token) != nil || token == "" {
		return raw, nil
	}
	mapped, err := fn(token)
	if err != nil {
		return nil, err
	}
	if doc[gotifyTokenKey], err = json.Marshal(mapped); err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// encryptStored encrypts credentials an earlier release stored in plain text and
// logs how many sealed ones the current key cannot open. It runs on every boot
// and writes only while there is something left to convert.
func (s *Store) encryptStored(ctx context.Context) error {
	converted, unreadable := 0, 0
	convert := func(value string) (string, error) {
		if strings.HasPrefix(value, sealedPrefix) {
			if _, err := s.seal.open(value); err != nil {
				unreadable++
			}
			return value, nil
		}
		if value != "" {
			converted++
		}
		return s.seal.seal(value)
	}

	// Credentials must not survive in freed database pages.
	if _, err := s.db.ExecContext(ctx, "PRAGMA secure_delete = ON"); err != nil {
		return fmt.Errorf("enable secure_delete: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("encrypt credentials: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Both queries are read completely before writing: there is one connection.
	readRows := func(query string) ([][3]string, error) {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var out [][3]string
		for rows.Next() {
			var r [3]string
			if err := rows.Scan(&r[0], &r[1], &r[2]); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}

	jobs, err := readRows("SELECT id, a_password, b_password FROM sync_jobs")
	if err != nil {
		return fmt.Errorf("read sync credentials: %w", err)
	}
	for _, r := range jobs {
		before := converted
		a, err := convert(r[1])
		if err != nil {
			return err
		}
		b, err := convert(r[2])
		if err != nil {
			return err
		}
		if converted == before {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE sync_jobs SET a_password = ?, b_password = ? WHERE id = ?", a, b, r[0]); err != nil {
			return fmt.Errorf("encrypt sync credentials: %w", err)
		}
	}

	feeds, err := readRows("SELECT id, sources, notifications FROM feeds")
	if err != nil {
		return fmt.Errorf("read feed credentials: %w", err)
	}
	for _, r := range feeds {
		before := converted
		var sources []FeedSource
		if r[1] != "" {
			if err := json.Unmarshal([]byte(r[1]), &sources); err != nil {
				return fmt.Errorf("decode feed sources: %w", err)
			}
		}
		for i := range sources {
			if sources[i].Password, err = convert(sources[i].Password); err != nil {
				return err
			}
		}
		notif, err := mapGotifyToken(json.RawMessage(r[2]), convert)
		if err != nil {
			return err
		}
		if converted == before {
			continue
		}
		raw, err := json.Marshal(sources)
		if err != nil {
			return fmt.Errorf("encode feed sources: %w", err)
		}
		if len(sources) == 0 {
			raw = []byte("[]")
		}
		if _, err := tx.ExecContext(ctx, "UPDATE feeds SET sources = ?, notifications = ? WHERE id = ?", string(raw), string(notif), r[0]); err != nil {
			return fmt.Errorf("encrypt feed credentials: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("encrypt credentials: %w", err)
	}

	if unreadable > 0 {
		s.log.Error("stored credentials cannot be decrypted: TIDYDAV_SECRET_KEY differs from the one they were saved with; "+
			"restore the old key or enter the passwords again", "count", unreadable)
	}
	if converted > 0 {
		s.log.Info("encrypted stored credentials", "count", converted)
		// Rewrites the file and empties the write-ahead log, which still hold the
		// plain text.
		for _, stmt := range []string{"VACUUM", "PRAGMA wal_checkpoint(TRUNCATE)"} {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("purge plain-text credentials: %w", err)
			}
		}
	}
	return nil
}
