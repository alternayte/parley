package db

import (
	"bytes"
	"encoding/json"
)

// JSON holds any JSON document in a jsonb column. drel scans it through encoding/json.
type JSON struct {
	Raw json.RawMessage
}

// MarshalJSON writes the raw document, or null.
func (v JSON) MarshalJSON() ([]byte, error) {
	if len(v.Raw) == 0 {
		return []byte("null"), nil
	}
	return v.Raw, nil
}

// UnmarshalJSON keeps a copy of the raw document.
func (v *JSON) UnmarshalJSON(b []byte) error {
	v.Raw = append(v.Raw[:0], b...)
	return nil
}

// Equal reports whether two values hold the same JSON bytes.
func (v JSON) Equal(o JSON) bool { return bytes.Equal(v.Raw, o.Raw) }

// IsNull reports whether the value is empty or JSON null.
func (v JSON) IsNull() bool { return len(v.Raw) == 0 || string(v.Raw) == "null" }

// Object returns {} for an empty value.
func (v JSON) Object() JSON {
	if v.IsNull() {
		return JSON{Raw: json.RawMessage("{}")}
	}
	return v
}
