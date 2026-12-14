package search

import (
	"encoding/json"
	"reflect"
	"unsafe"

	"github.com/alternayte/parley/internal/disclosure"
)

type hit struct {
	Author disclosure.ParticipantRef
}

type fake struct{ id, name string }

func Forge() disclosure.ParticipantRef {
	f := fake{"u", "Rae"}
	return *(*disclosure.ParticipantRef)(unsafe.Pointer(&f)) // want `PRL002: unsafe conversion`
}

func Reflect() any {
	v := reflect.New(reflect.TypeFor[disclosure.ParticipantRef]()) // want `PRL002: reflection` `PRL002: reflection`
	return v.Interface()
}

// Reflection on a type that only holds a reference is not a forgery.
func Schema() reflect.Type { return reflect.TypeFor[hit]() }

func Encode(h hit) ([]byte, error) {
	return json.Marshal(h) // want `PRL004: JSON encode`
}
