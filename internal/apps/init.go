package apps

import (
	"github.com/alternayte/drel"
	"github.com/google/uuid"
)

func newV4() any { return uuid.New() }

func init() {
	// Client-visible IDs are random UUIDv4 (D-23).
	drel.SetKeyGenerator(AppMeta, newV4)
	drel.SetKeyGenerator(AppSecretMeta, newV4)
	drel.SetKeyGenerator(DataKeyMeta, newV4)
	drel.SetKeyGenerator(SettingChangeMeta, newV4)
}
