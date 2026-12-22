package httpkit

import (
	_ "embed"
	"fmt"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"go.yaml.in/yaml/v3"
)

const jsonContentType = "application/json"

// examples.yaml has, per operation id, the named examples of the request body and of each success status.
//
//go:embed examples.yaml
var examplesYAML []byte

type namedExample struct {
	Summary string `yaml:"summary"`
	Value   any    `yaml:"value"`
}

type operationExamples struct {
	Request   map[string]namedExample            `yaml:"request"`
	Responses map[string]map[string]namedExample `yaml:"responses"`
}

var documentedExamples = mustReadExamples()

func mustReadExamples() map[string]operationExamples {
	var out map[string]operationExamples
	if err := yaml.Unmarshal(examplesYAML, &out); err != nil {
		panic(fmt.Sprintf("httpkit: read examples.yaml: %v", err))
	}
	return out
}

// ListExampleOperations is every operation id with documented examples; a test checks each one against its schema.
func ListExampleOperations() []string {
	ids := make([]string, 0, len(documentedExamples))
	for id := range documentedExamples {
		ids = append(ids, id)
	}
	return ids
}

// addExamples puts the documented examples on op before huma fills the schemas, and describes the default status.
func addExamples(op *huma.Operation, status int, description string) {
	op.Responses = map[string]*huma.Response{}
	op.Responses[strconv.Itoa(status)] = &huma.Response{Description: description}
	documented, ok := documentedExamples[op.OperationID]
	if !ok {
		return
	}
	if len(documented.Request) > 0 {
		op.RequestBody = &huma.RequestBody{Content: map[string]*huma.MediaType{jsonContentType: {Examples: toHumaExamples(documented.Request)}}}
	}
	for code, named := range documented.Responses {
		response, ok := op.Responses[code]
		if !ok {
			response = &huma.Response{}
			op.Responses[code] = response
		}
		response.Content = map[string]*huma.MediaType{jsonContentType: {Examples: toHumaExamples(named)}}
	}
}

func toHumaExamples(named map[string]namedExample) map[string]*huma.Example {
	out := make(map[string]*huma.Example, len(named))
	for name, ex := range named {
		out[name] = &huma.Example{Summary: ex.Summary, Value: ex.Value}
	}
	return out
}
