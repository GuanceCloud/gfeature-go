package gfeature

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

func decodeJSONLimit(reader io.Reader, maximum int64, target any) error {
	data, err := io.ReadAll(io.LimitReader(reader, maximum+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > maximum {
		return fmt.Errorf("JSON payload exceeds %d bytes", maximum)
	}
	if err := strictjson.RejectDuplicateKeys(data); err != nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return err
	}
	return nil
}
