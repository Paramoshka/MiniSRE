package tools

import (
	"context"
	"encoding/json"
	"errors"

	"mini-sre/internal/remote"
)

// PipelineSource owns one tool's complete pipeline contract: its model-visible
// argument schema, validation and stage preparation, and result interpretation.
type PipelineSource struct {
	// Schema customizes the tool schema after host_id is removed. Nil keeps the
	// standalone arguments as the pipeline arguments.
	Schema func(schema map[string]any)

	Stage func(ctx context.Context, t *Tools, args toolArgs) (remote.Stage, error)

	ExitOK func(code int) bool // nil means only exit code 0 is successful

	// AdjustResult changes a generic execution result and returns a notice placed
	// before the formatted pipeline output.
	AdjustResult func(args toolArgs, result *remote.PipelineResult) string

	// ResultDetails formats source-specific captured artifacts after stage statuses.
	ResultDetails func(result remote.PipelineResult) string
}

func pipelineCommand(build func(toolArgs) (remote.Command, error)) *PipelineSource {
	return &PipelineSource{Stage: func(_ context.Context, _ *Tools, args toolArgs) (remote.Stage, error) {
		cmd, err := build(args)
		if err != nil {
			return remote.Stage{}, err
		}
		return remote.Stage{Commands: []remote.Command{cmd}}, nil
	}}
}

func pipelineStatic(build func() remote.Command) *PipelineSource {
	return pipelineCommand(func(toolArgs) (remote.Command, error) { return build(), nil })
}

func pipelineStage(fn func(ctx context.Context, t *Tools, args toolArgs) (remote.Stage, error)) *PipelineSource {
	return &PipelineSource{Stage: fn}
}

func pipelineExit(source *PipelineSource, ok func(code int) bool) *PipelineSource {
	source.ExitOK = ok
	return source
}

var diagnosticExit = func(code int) bool { return code == 1 }

func pipelineSchema(toolParameters json.RawMessage, source *PipelineSource) (map[string]any, error) {
	var schema map[string]any
	if err := json.Unmarshal(toolParameters, &schema); err != nil {
		return nil, errors.New("tools: invalid tool schema")
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return nil, errors.New("tools: invalid tool schema")
	}
	delete(properties, "host_id")
	if source != nil && source.Schema != nil {
		source.Schema(schema)
	}
	return schema, nil
}

func pipelineParameters(toolParameters json.RawMessage, source *PipelineSource) (json.RawMessage, error) {
	schema, err := pipelineSchema(toolParameters, source)
	if err != nil {
		return nil, err
	}
	parameters, err := json.Marshal(schema)
	if err != nil {
		return nil, errors.New("tools: invalid tool schema")
	}
	return parameters, nil
}

func findDefinition(name string) (Definition, bool) {
	for _, def := range definitions() {
		if def.Name == name {
			return def, true
		}
	}
	return Definition{}, false
}

func (d Definition) pipelineArgs(raw json.RawMessage) (toolArgs, error) {
	if d.Pipeline == nil {
		return toolArgs{}, errors.New("tools: invalid pipeline source")
	}
	parameters, err := pipelineParameters(d.Parameters, d.Pipeline)
	if err != nil {
		return toolArgs{}, err
	}
	properties, err := schemaProperties(parameters)
	if err != nil {
		return toolArgs{}, err
	}
	var fields map[string]json.RawMessage
	if len(raw) != 0 {
		if err := decodeObject(raw, &fields); err != nil {
			return toolArgs{}, err
		}
	}
	for key := range fields {
		if key == "host_id" {
			return toolArgs{}, errors.New("tools: invalid source argument; host_id belongs to the pipeline")
		}
		if _, ok := properties[key]; !ok {
			return toolArgs{}, errors.New("tools: invalid source argument; host_id belongs to the pipeline")
		}
	}
	return decodeArgs(raw)
}
