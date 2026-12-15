package apps

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"

	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

// Keyring holds the master key and caches unwrapped data keys (D-13).
type Keyring struct {
	master []byte
	mu     sync.RWMutex
	cache  map[uuid.UUID][]byte // uuid.Nil = instance key
}

// NewKeyring returns a keyring for one master key.
func NewKeyring(master []byte) (*Keyring, error) {
	if len(master) != KeySize {
		return nil, fmt.Errorf("master key must be %d bytes", KeySize)
	}
	return &Keyring{master: append([]byte(nil), master...), cache: map[uuid.UUID][]byte{}}, nil
}

// Sealed is an encrypted value.
type Sealed struct {
	Ciphertext []byte
	Nonce      []byte
	KeyVersion int
}

func wrapAAD(appID uuid.UUID) []byte {
	if appID == uuid.Nil {
		return []byte("parley:data_key:instance")
	}
	return []byte("parley:data_key:" + appID.String())
}

var b64 = base64.StdEncoding

// DataKey returns the data key of an app (uuid.Nil = the instance key). It runs in the transaction of ctx,
// which must be scoped to that app (or to the instance), and creates the key when it does not exist.
func (k *Keyring) DataKey(ctx context.Context, appID uuid.UUID) ([]byte, error) {
	k.mu.RLock()
	key, ok := k.cache[appID]
	k.mu.RUnlock()
	if ok {
		return key, nil
	}
	tx := drel.MustFromContext(ctx)
	repo := drel.NewTxRepository(tx, DataKeyMeta).AsNoTracking()
	var q *drel.TxQueryBuilder[DataKey]
	if appID == uuid.Nil {
		q = repo.Where(DataKeys.AppID.IsNull())
	} else {
		q = repo.Where(DataKeys.AppID.Eq(&appID))
	}
	row, err := q.FirstOrNil(ctx)
	if err != nil {
		return nil, fmt.Errorf("load data key: %w", err)
	}
	if row == nil {
		key, err = k.createDataKey(ctx, appID)
		if err != nil {
			return nil, err
		}
	} else {
		key, err = k.unwrap(appID, row)
		if err != nil {
			return nil, err
		}
	}
	k.mu.Lock()
	k.cache[appID] = key
	k.mu.Unlock()
	return key, nil
}

func (k *Keyring) unwrap(appID uuid.UUID, row *DataKey) ([]byte, error) {
	ct, err1 := b64.DecodeString(row.WrappedKey)
	nonce, err2 := b64.DecodeString(row.Nonce)
	if err1 != nil || err2 != nil {
		return nil, errors.New("data key is not valid base64")
	}
	key, err := Open(k.master, ct, nonce, wrapAAD(appID))
	if err != nil {
		return nil, errors.New("the master key does not open the data key: check PARLEY_MASTER_KEY")
	}
	return key, nil
}

func (k *Keyring) createDataKey(ctx context.Context, appID uuid.UUID) ([]byte, error) {
	key, err := NewKey()
	if err != nil {
		return nil, err
	}
	ct, nonce, err := Seal(k.master, key, wrapAAD(appID))
	if err != nil {
		return nil, err
	}
	row := &DataKey{WrappedKey: b64.EncodeToString(ct), Nonce: b64.EncodeToString(nonce), KeyVersion: 1}
	if appID != uuid.Nil {
		id := appID
		row.AppID = &id
	}
	drel.NewTxRepository(drel.MustFromContext(ctx), DataKeyMeta).Add(row)
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return nil, fmt.Errorf("store data key: %w", err)
	}
	return key, nil
}

// Seal encrypts plaintext under the data key of an app. aad binds the value to its place.
func (k *Keyring) Seal(ctx context.Context, appID uuid.UUID, plaintext, aad []byte) (Sealed, error) {
	key, err := k.DataKey(ctx, appID)
	if err != nil {
		return Sealed{}, err
	}
	ct, nonce, err := Seal(key, plaintext, aad)
	if err != nil {
		return Sealed{}, err
	}
	return Sealed{Ciphertext: ct, Nonce: nonce, KeyVersion: 1}, nil
}

// Open decrypts a value sealed by Seal.
func (k *Keyring) Open(ctx context.Context, appID uuid.UUID, s Sealed, aad []byte) ([]byte, error) {
	key, err := k.DataKey(ctx, appID)
	if err != nil {
		return nil, err
	}
	return Open(key, s.Ciphertext, s.Nonce, aad)
}

// Derive returns a 32-byte key for one purpose (handles, distinct hashes, ...) derived from the app data key.
func (k *Keyring) Derive(ctx context.Context, appID uuid.UUID, purpose string) ([]byte, error) {
	key, err := k.DataKey(ctx, appID)
	if err != nil {
		return nil, err
	}
	out, err := hkdf.Key(sha256.New, key, nil, "parley:"+purpose, KeySize)
	if err != nil {
		return nil, fmt.Errorf("derive key: %w", err)
	}
	return out, nil
}

// Forget drops a cached data key (after an app's key is destroyed).
func (k *Keyring) Forget(appID uuid.UUID) {
	k.mu.Lock()
	delete(k.cache, appID)
	k.mu.Unlock()
}

// Rewrap re-encrypts the data key of one app (uuid.Nil = instance) from the old master key to newMaster.
// A key that already opens with newMaster is left as it is, so a failed rotation can run again.
func Rewrap(ctx context.Context, appID uuid.UUID, oldMaster, newMaster []byte) (bool, error) {
	tx := drel.MustFromContext(ctx)
	repo := drel.NewTxRepository(tx, DataKeyMeta)
	var q *drel.TxQueryBuilder[DataKey]
	if appID == uuid.Nil {
		q = repo.Where(DataKeys.AppID.IsNull())
	} else {
		q = repo.Where(DataKeys.AppID.Eq(&appID))
	}
	row, err := q.FirstOrNil(ctx)
	if err != nil || row == nil {
		return false, err
	}
	ct, _ := b64.DecodeString(row.WrappedKey)
	nonce, _ := b64.DecodeString(row.Nonce)
	if _, err := Open(newMaster, ct, nonce, wrapAAD(appID)); err == nil {
		return false, nil
	}
	key, err := Open(oldMaster, ct, nonce, wrapAAD(appID))
	if err != nil {
		return false, fmt.Errorf("data key of %s opens with neither master key", appID)
	}
	nct, nnonce, err := Seal(newMaster, key, wrapAAD(appID))
	if err != nil {
		return false, err
	}
	row.WrappedKey = b64.EncodeToString(nct)
	row.Nonce = b64.EncodeToString(nnonce)
	row.KeyVersion++
	return true, nil
}

// RotateMaster re-wraps every data key (each app and the instance) under newMaster.
// It returns the number of keys it changed. It can run again after a failure.
func RotateMaster(ctx context.Context, d interface {
	InApp(context.Context, uuid.UUID, func(context.Context) error, ...drel.TxOption) error
	InInstance(context.Context, func(context.Context) error, ...drel.TxOption) error
}, oldMaster, newMaster []byte) (int, error) {
	var ids []uuid.UUID
	err := d.InInstance(ctx, func(ctx context.Context) error {
		rows, err := drel.NewTxRepository(drel.MustFromContext(ctx), AppMeta).AsNoTracking().All(ctx)
		if err != nil {
			return fmt.Errorf("list apps: %w", err)
		}
		for _, r := range rows {
			ids = append(ids, r.ID())
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	n := 0
	rewrap := func(id uuid.UUID) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			changed, err := Rewrap(ctx, id, oldMaster, newMaster)
			if changed {
				n++
			}
			return err
		}
	}
	if err := d.InInstance(ctx, rewrap(uuid.Nil)); err != nil {
		return n, err
	}
	for _, id := range ids {
		if err := d.InApp(ctx, id, rewrap(id)); err != nil {
			return n, err
		}
	}
	return n, nil
}

// ImportDataKey stores key as the data key of an app that moves in from another instance (REQ-OPS-005), wrapped
// with this instance's master key. It runs in the app's transaction and fails when the app has a data key.
func (k *Keyring) ImportDataKey(ctx context.Context, appID uuid.UUID, key []byte) error {
	if len(key) != KeySize {
		return errors.New("the data key must have 32 bytes")
	}
	ct, nonce, err := Seal(k.master, key, wrapAAD(appID))
	if err != nil {
		return err
	}
	id := appID
	drel.NewTxRepository(drel.MustFromContext(ctx), DataKeyMeta).Add(&DataKey{AppID: &id, WrappedKey: b64.EncodeToString(ct),
		Nonce: b64.EncodeToString(nonce), KeyVersion: 1})
	if err := drel.MustFromContext(ctx).SaveChanges(ctx); err != nil {
		return fmt.Errorf("store data key: %w", err)
	}
	k.mu.Lock()
	k.cache[appID] = key
	k.mu.Unlock()
	return nil
}
