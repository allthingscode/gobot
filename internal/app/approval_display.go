package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const approvalPrefix = "**Approval Required**\nTool:\n```\n"
const approvalMiddle = "\n```\nArgs:\n```\n"
const approvalSuffix = "\n```"

// genericApprovalText accepts only the exact canonical envelope emitted by HITL.
func genericApprovalText(text string) (string, error) {
	if !strings.HasPrefix(text, approvalPrefix) || !strings.HasSuffix(text, approvalSuffix) {
		return "", fmt.Errorf("invalid envelope")
	}
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(text, approvalPrefix), approvalSuffix), approvalMiddle)
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid envelope fields")
	}
	var tool string
	var args any
	if err := json.Unmarshal([]byte(parts[0]), &tool); err != nil {
		return "", fmt.Errorf("decode tool: %w", err)
	}
	if tool == "save_gmail_reply_draft" {
		return "", fmt.Errorf("invalid draft approval format")
	}
	dec := json.NewDecoder(strings.NewReader(parts[1]))
	dec.UseNumber()
	if err := dec.Decode(&args); err != nil {
		return "", fmt.Errorf("decode arguments: %w", err)
	}
	if err := validateApprovalEnvelope(parts, tool, args); err != nil {
		return "", err
	}
	return formatApprovalText(tool, args)
}

func validateApprovalEnvelope(parts []string, tool string, args any) error {
	if args != nil {
		if _, ok := args.(map[string]any); !ok {
			return fmt.Errorf("arguments must be an object")
		}
	}
	toolJSON, err := json.Marshal(tool)
	if err != nil {
		return fmt.Errorf("encode tool: %w", err)
	}
	argsJSON, err := json.MarshalIndent(args, "", "  ")
	if err != nil {
		return fmt.Errorf("encode arguments: %w", err)
	}
	protect := func(b []byte) string { return strings.ReplaceAll(string(b), "`", `\u0060`) }
	if parts[0] != protect(toolJSON) || parts[1] != protect(argsJSON) {
		return fmt.Errorf("noncanonical approval envelope")
	}
	return nil
}

func formatApprovalText(tool string, args any) (string, error) {
	var b bytes.Buffer
	b.WriteString("Approval required\nTool:\n")
	if err := renderApprovalValue(&b, tool, 0); err != nil {
		return "", err
	}
	b.WriteString("Arguments:\n")
	if err := renderApprovalValue(&b, args, 0); err != nil {
		return "", err
	}
	if b.Len() > 4096 {
		return "", fmt.Errorf("approval message too long: %d bytes (maximum 4096)", b.Len())
	}
	return b.String(), nil
}

func renderApprovalValue(b *bytes.Buffer, value any, depth int) error {
	indent := strings.Repeat("  ", depth)
	switch v := value.(type) {
	case string:
		return renderApprovalString(b, v, indent)
	case map[string]any:
		return renderApprovalObject(b, v, depth, indent)
	case []any:
		return renderApprovalArray(b, v, depth, indent)
	case nil:
		fmt.Fprintf(b, "%snull\n", indent)
	case bool:
		fmt.Fprintf(b, "%sboolean: %t\n", indent, v)
	case json.Number:
		fmt.Fprintf(b, "%snumber: %s\n", indent, v)
	default:
		return fmt.Errorf("unsupported approval value")
	}
	return nil
}

func renderApprovalString(b *bytes.Buffer, v, indent string) error {
	if !utf8.ValidString(v) {
		return fmt.Errorf("invalid UTF-8")
	}
	for _, r := range v {
		if r != '\n' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)) {
			return fmt.Errorf("unsupported control character U+%04X", r)
		}
	}
	lines := strings.Split(v, "\n")
	fmt.Fprintf(b, "%sstring (%d bytes, %d lines):\n", indent, len(v), len(lines))
	for _, line := range lines {
		fmt.Fprintf(b, "%s| %s\n", indent, line)
	}
	return nil
}

func renderApprovalObject(b *bytes.Buffer, v map[string]any, depth int, indent string) error {
	fmt.Fprintf(b, "%sobject (%d fields):\n", indent, len(v))
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%skey:\n", indent)
		if err := renderApprovalValue(b, k, depth+1); err != nil {
			return err
		}
		fmt.Fprintf(b, "%svalue:\n", indent)
		if err := renderApprovalValue(b, v[k], depth+1); err != nil {
			return err
		}
	}
	return nil
}

func renderApprovalArray(b *bytes.Buffer, v []any, depth int, indent string) error {
	fmt.Fprintf(b, "%sarray (%d items):\n", indent, len(v))
	for i, item := range v {
		fmt.Fprintf(b, "%sitem %d:\n", indent, i)
		if err := renderApprovalValue(b, item, depth+1); err != nil {
			return err
		}
	}
	return nil
}
