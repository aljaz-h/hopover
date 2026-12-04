package report

import (
	"reflect"
	"strings"
)

// Normalize makes every nil slice an empty one so the JSON always has "[]"
// where the schema has a list (fields tagged omitempty are left alone).
func Normalize(v any) { normalize(reflect.ValueOf(v)) }

func normalize(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			normalize(v.Elem())
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			fv := v.Field(i)
			if fv.Kind() == reflect.Slice && fv.IsNil() && fv.CanSet() && !strings.Contains(tag, "omitempty") {
				fv.Set(reflect.MakeSlice(fv.Type(), 0, 0))
			}
			normalize(fv)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			normalize(v.Index(i))
		}
	}
}
