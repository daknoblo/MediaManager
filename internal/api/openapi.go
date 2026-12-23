package api

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/daknoblo/MediaManager/internal/agent"
)

// openapi describes the HTTP interface. It is written from the operations by
// "make openapi", and a test makes sure that it is current.
//
//go:embed openapi.yaml
var openapi []byte

// field keeps the order of what is written by hand; schemas are sorted.
type field struct {
	name  string
	value any
}

type fields []field

var plainKey = regexp.MustCompile(`^[A-Za-z_/{}$][A-Za-z0-9_/{}.$-]*$`)

func quote(text string) string {
	raw, _ := json.Marshal(text)
	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(raw))
}

// write prints a value as YAML: strings in quotes, everything else one per line.
func write(b *strings.Builder, v any, indent int) {
	pad := strings.Repeat("  ", indent)
	one := func(name string, v any) {
		if !plainKey.MatchString(name) {
			name = quote(name)
		}
		b.WriteString(pad + name + ":")
		child(b, v, indent)
	}
	switch v := v.(type) {
	case fields:
		for _, f := range v {
			one(f.name, f.value)
		}
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(v)) {
			one(name, v[name])
		}
	case []any:
		for _, item := range v {
			b.WriteString(pad + "-")
			child(b, item, indent)
		}
	}
}

func child(b *strings.Builder, v any, indent int) {
	switch v := v.(type) {
	case string:
		b.WriteString(" " + quote(v) + "\n")
	case fields, map[string]any, []any:
		var inner strings.Builder
		write(&inner, v, indent+1)
		if inner.Len() == 0 {
			if _, list := v.([]any); list {
				b.WriteString(" []\n")
			} else {
				b.WriteString(" {}\n")
			}
			return
		}
		b.WriteString("\n" + inner.String())
	default:
		fmt.Fprintf(b, " %v\n", v)
	}
}

func loose(s *jsonschema.Schema) map[string]any {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(err)
	}
	return out
}

func permission(op *agent.Op) string {
	switch op.Access {
	case agent.Approved:
		return "Needs any valid token."
	case agent.Personal:
		return "Needs a token that may use personal data."
	}
	needed := []string{string(op.Access)}
	for _, p := range op.Also {
		needed = append(needed, string(p))
	}
	return "Needs " + strings.Join(needed, " and ") + "."
}

// describe writes the description of all operations.
func describe(ops []*agent.Op) string {
	paths := map[string]fields{}
	var order []string
	for _, op := range ops {
		method, path, _ := strings.Cut(op.Route, " ")
		input := loose(op.Input)
		properties, _ := input["properties"].(map[string]any)
		required, _ := input["required"].([]any)
		inPath := pathParams(op.Route)
		var params []any
		add := func(name, where string, needed bool) {
			schema, _ := properties[name].(map[string]any)
			p := fields{{"name", name}, {"in", where}}
			if needed {
				p = append(p, field{"required", true})
			}
			if text, ok := schema["description"]; ok {
				p = append(p, field{"description", text})
				delete(schema, "description")
			}
			params = append(params, append(p, field{"schema", schema}))
			delete(properties, name)
			required = slices.DeleteFunc(required, func(v any) bool { return v == name })
		}
		for _, name := range inPath {
			add(name, "path", true)
		}
		about := fields{{"operationId", op.Name}, {"summary", op.Title}, {"description", op.Description + " " + permission(op)}}
		if method == "GET" {
			for _, name := range slices.Sorted(maps.Keys(properties)) {
				add(name, "query", slices.Contains(required, any(name)))
			}
		}
		if len(params) > 0 {
			about = append(about, field{"parameters", params})
		}
		if method != "GET" && len(properties) > 0 {
			input["required"] = required
			if len(required) == 0 {
				delete(input, "required")
			}
			about = append(about, field{"requestBody", fields{{"required", len(required) > 0}, {"content", map[string]any{"application/json": map[string]any{"schema": input}}}}})
		}
		about = append(about, field{"responses", fields{
			{"200", fields{{"description", "OK"}, {"content", map[string]any{"application/json": map[string]any{"schema": loose(op.Output)}}}}},
			{"default", map[string]any{"$ref": "#/components/responses/Error"}},
		}})
		if paths[path] == nil {
			order = append(order, path)
		}
		paths[path] = append(paths[path], field{strings.ToLower(method), about})
	}
	all := fields{}
	for _, path := range order {
		all = append(all, field{path, paths[path]})
	}
	doc := fields{
		{"openapi", "3.1.0"},
		{"info", fields{{"title", "MediaManager"}, {"version", "1"}, {"description", "Interface for programs, on an internal port only. The same operations are available as MCP tools under /mcp."}}},
		{"servers", []any{map[string]any{"url": "http://mediamanager:8081" + Prefix}}},
		{"security", []any{map[string]any{"token": []any{}}}},
		{"paths", all},
		{"components", fields{
			{"securitySchemes", map[string]any{"token": map[string]any{"type": "http", "scheme": "bearer", "description": "Created in the profile of an account and shown once."}}},
			{"responses", map[string]any{"Error": map[string]any{"description": "The request was refused or failed.", "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
				"type": "object", "required": []any{"error"}, "properties": map[string]any{"error": map[string]any{"type": "object", "required": []any{"code", "message"},
					"properties": map[string]any{"code": map[string]any{"type": "string"}, "message": map[string]any{"type": "string"}}}}}}}}}},
		}},
	}
	var b strings.Builder
	b.WriteString("# Written by \"make openapi\". Do not edit.\n")
	write(&b, doc, 0)
	return b.String()
}
