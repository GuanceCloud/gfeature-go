package center

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
)

const maxRequestBodyBytes = 1 << 20

func decodeRequestJSON(writer http.ResponseWriter, request *http.Request, target any) error {
	request.Body = http.MaxBytesReader(writer, request.Body, maxRequestBodyBytes)
	payload, err := io.ReadAll(request.Body)
	if err != nil {
		return err
	}
	if err := strictjson.RejectDuplicateKeys(payload); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("JSON payload contains multiple values")
		}
		return err
	}
	return nil
}
