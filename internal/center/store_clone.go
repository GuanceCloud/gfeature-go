package center

import (
	"reflect"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

func cloneSnapshot(input evaluator.Snapshot) evaluator.Snapshot {
	output := input
	output.Segments = make(map[string]evaluator.Segment, len(input.Segments))
	for key, segment := range input.Segments {
		output.Segments[key] = cloneSegment(segment)
	}
	output.Flags = make(map[string]evaluator.Flag, len(input.Flags))
	for key, flag := range input.Flags {
		output.Flags[key] = cloneFlag(flag)
	}
	if input.Integrity != nil {
		integrity := *input.Integrity
		output.Integrity = &integrity
	}
	return output
}

func cloneSegment(segment evaluator.Segment) evaluator.Segment {
	output := segment
	output.Included = append([]string(nil), segment.Included...)
	output.Excluded = append([]string(nil), segment.Excluded...)
	output.Conditions = cloneConditions(segment.Conditions)
	return output
}

func cloneFlag(flag evaluator.Flag) evaluator.Flag {
	output := flag
	output.Variants = cloneMap(flag.Variants)
	output.Prerequisites = append([]evaluator.Prerequisite(nil), flag.Prerequisites...)
	output.Rules = cloneRules(flag.Rules)
	output.Metadata = cloneMap(flag.Metadata)
	return output
}

func cloneRules(input []evaluator.Rule) []evaluator.Rule {
	output := make([]evaluator.Rule, len(input))
	for index, rule := range input {
		output[index] = rule
		output[index].Conditions = cloneConditions(rule.Conditions)
		if rule.ConditionGroups != nil {
			output[index].ConditionGroups = make([][]evaluator.Condition, len(rule.ConditionGroups))
			for groupIndex, group := range rule.ConditionGroups {
				output[index].ConditionGroups[groupIndex] = cloneConditions(group)
			}
		}
		if rule.MatchTrafficBps != nil {
			exposure := *rule.MatchTrafficBps
			output[index].MatchTrafficBps = &exposure
		}
		output[index].Percentage = append([]evaluator.Allocation(nil), rule.Percentage...)
		if rule.Serve != nil {
			serve := *rule.Serve
			output[index].Serve = &serve
		}
		if rule.TimeWindow != nil {
			window := *rule.TimeWindow
			output[index].TimeWindow = &window
		}
	}
	return output
}

func cloneConditions(input []evaluator.Condition) []evaluator.Condition {
	if input == nil {
		return nil
	}
	output := make([]evaluator.Condition, len(input))
	for index, condition := range input {
		output[index] = condition
		output[index].Value = cloneValue(condition.Value)
		if condition.Values != nil {
			output[index].Values = make([]any, len(condition.Values))
			for valueIndex, value := range condition.Values {
				output[index].Values[valueIndex] = cloneValue(value)
			}
		}
	}
	return output
}

func cloneMap(input map[string]any) map[string]any {
	if input == nil {
		return nil
	}
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = cloneValue(value)
	}
	return output
}

func cloneValue(value any) any {
	if value == nil {
		return nil
	}
	return cloneReflect(reflect.ValueOf(value)).Interface()
}

func cloneReflect(value reflect.Value) reflect.Value {
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		output := reflect.New(value.Type()).Elem()
		output.Set(cloneReflect(value.Elem()))
		return output
	case reflect.Map:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		output := reflect.MakeMapWithSize(value.Type(), value.Len())
		iterator := value.MapRange()
		for iterator.Next() {
			output.SetMapIndex(iterator.Key(), cloneReflect(iterator.Value()))
		}
		return output
	case reflect.Slice:
		if value.IsNil() {
			return reflect.Zero(value.Type())
		}
		output := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
		for index := 0; index < value.Len(); index++ {
			output.Index(index).Set(cloneReflect(value.Index(index)))
		}
		return output
	case reflect.Array:
		output := reflect.New(value.Type()).Elem()
		for index := 0; index < value.Len(); index++ {
			output.Index(index).Set(cloneReflect(value.Index(index)))
		}
		return output
	default:
		return value
	}
}
