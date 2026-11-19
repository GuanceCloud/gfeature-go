package evaluator

import "reflect"

func cloneJSONValue(input any) any {
	if input == nil {
		return nil
	}
	return cloneJSONReflect(reflect.ValueOf(input)).Interface()
}

func cloneJSONReflect(input reflect.Value) reflect.Value {
	switch input.Kind() {
	case reflect.Interface:
		if input.IsNil() {
			return reflect.Zero(input.Type())
		}
		cloned := cloneJSONReflect(input.Elem())
		result := reflect.New(input.Type()).Elem()
		result.Set(cloned)
		return result
	case reflect.Map:
		if input.IsNil() {
			return reflect.Zero(input.Type())
		}
		result := reflect.MakeMapWithSize(input.Type(), input.Len())
		iterator := input.MapRange()
		for iterator.Next() {
			result.SetMapIndex(iterator.Key(), cloneJSONReflect(iterator.Value()))
		}
		return result
	case reflect.Slice:
		if input.IsNil() {
			return reflect.Zero(input.Type())
		}
		result := reflect.MakeSlice(input.Type(), input.Len(), input.Len())
		for index := 0; index < input.Len(); index++ {
			result.Index(index).Set(cloneJSONReflect(input.Index(index)))
		}
		return result
	case reflect.Array:
		result := reflect.New(input.Type()).Elem()
		for index := 0; index < input.Len(); index++ {
			result.Index(index).Set(cloneJSONReflect(input.Index(index)))
		}
		return result
	default:
		return input
	}
}
