package fssupport

import "reflect"

// Gobra does not model structural interface cases in a Go type switch.
func ErrorWrappers(err error) (SingleUnwrapper, MultiUnwrapper) {
	switch e := err.(type) {
	case SingleUnwrapper:
		return e, nil
	case MultiUnwrapper:
		return nil, e
	default:
		return nil, nil
	}
}

func SameErrorType(a, b error) bool {
	return reflect.TypeOf(a) == reflect.TypeOf(b)
}

func ComparableError(err error) bool {
	return err != nil && comparableValue(reflect.ValueOf(err))
}

// Check the type even for an empty array: it can have a non-comparable
// element type without containing any non-comparable values to inspect.
// Interface fields need the same check on their dynamic values.
func comparableValue(v reflect.Value) bool {
	if !v.Type().Comparable() {
		return false
	}
	switch v.Kind() {
	case reflect.Interface:
		return v.IsNil() || comparableValue(v.Elem())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !comparableValue(v.Field(i)) {
				return false
			}
		}
	case reflect.Array:
		// A comparable zero-sized element cannot contain an interface
		// value. Even a very long array then needs no element checks.
		if v.Type().Elem().Size() == 0 {
			return true
		}
		switch v.Type().Elem().Kind() {
		case reflect.Interface, reflect.Struct, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				if !comparableValue(v.Index(i)) {
					return false
				}
			}
		}
	}
	return true
}
