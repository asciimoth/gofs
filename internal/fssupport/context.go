package fssupport

import (
	"context"
	"reflect"
)

// NilContext handles typed nils before invoking caller-supplied methods.
func NilContext(ctx context.Context) bool {
	switch v := reflect.ValueOf(ctx); v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

// DoneReady polls a context's Done channel without calling user code under the view lock.
func DoneReady(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
