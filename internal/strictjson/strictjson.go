package strictjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf8"
)

const maxNestingDepth = 128

// RejectDuplicateKeys validates one JSON value and rejects duplicate object keys.
func RejectDuplicateKeys(data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("JSON payload is not valid UTF-8")
	}
	if err := rejectUnpairedSurrogates(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := walkValue(decoder, 0); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("JSON payload contains multiple values")
		}
		return err
	}
	return nil
}

func rejectUnpairedSurrogates(data []byte) error {
	inString := false
	for index := 0; index < len(data); index++ {
		switch data[index] {
		case '"':
			inString = !inString
		case '\\':
			if !inString || index+1 >= len(data) {
				continue
			}
			index++
			if data[index] != 'u' || index+4 >= len(data) {
				continue
			}
			value, ok := hexCodeUnit(data[index+1 : index+5])
			if !ok {
				continue
			}
			if value >= 0xDC00 && value <= 0xDFFF {
				return fmt.Errorf("JSON string contains an unpaired Unicode surrogate")
			}
			if value >= 0xD800 && value <= 0xDBFF {
				if index+10 >= len(data) || data[index+5] != '\\' || data[index+6] != 'u' {
					return fmt.Errorf("JSON string contains an unpaired Unicode surrogate")
				}
				low, valid := hexCodeUnit(data[index+7 : index+11])
				if !valid || low < 0xDC00 || low > 0xDFFF {
					return fmt.Errorf("JSON string contains an unpaired Unicode surrogate")
				}
				index += 10
				continue
			}
			index += 4
		}
	}
	return nil
}

func hexCodeUnit(value []byte) (uint16, bool) {
	var result uint16
	for _, character := range value {
		result <<= 4
		switch {
		case character >= '0' && character <= '9':
			result += uint16(character - '0')
		case character >= 'a' && character <= 'f':
			result += uint16(character-'a') + 10
		case character >= 'A' && character <= 'F':
			result += uint16(character-'A') + 10
		default:
			return 0, false
		}
	}
	return result, true
}

func walkValue(decoder *json.Decoder, depth int) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	depth++
	if depth > maxNestingDepth {
		return fmt.Errorf("JSON nesting exceeds depth %d", maxNestingDepth)
	}
	switch delimiter {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("JSON object key must be a string")
			}
			if _, duplicate := seen[key]; duplicate {
				return fmt.Errorf("duplicate JSON object key %q", key)
			}
			seen[key] = struct{}{}
			if err := walkValue(decoder, depth); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := walkValue(decoder, depth); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
	_, err = decoder.Token()
	return err
}
