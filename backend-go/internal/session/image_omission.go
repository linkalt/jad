package session

import (
	"bytes"
	"encoding/json"
	"fmt"
)

const toolImageOmittedNotice = "Tool image omitted from this request: the selected model endpoint rejected image input. The image is unavailable to inspect in this request; use an image-capable model to inspect it."

type imageInputUnsupportedError interface {
	ImageInputUnsupported() bool
}

// omitToolOutputImages replaces direct input_image parts inside function_call_output.output
// arrays with an explicit input_text notice, returning a copy-on-write request body when
// at least one tool-output image is present and no input_image exists in any other location
// (such as user messages or nested structured fields).
func omitToolOutputImages(request json.RawMessage) (json.RawMessage, int, bool, error) {
	fields, err := decodeJSONObject(request)
	if err != nil {
		return nil, 0, false, err
	}
	inputIndex := -1
	for index, field := range fields {
		if field.key == "input" {
			inputIndex = index
			break
		}
	}
	if inputIndex < 0 {
		return request, 0, false, nil
	}
	trimmedInput := bytes.TrimSpace(fields[inputIndex].value)
	if len(trimmedInput) == 0 || trimmedInput[0] != '[' {
		return request, 0, false, nil
	}
	items, err := decodeJSONArray(trimmedInput)
	if err != nil {
		return nil, 0, false, fmt.Errorf("decode request input array: %w", err)
	}

	noticePart, err := json.Marshal(inputTextContent{Type: "input_text", Text: toolImageOmittedNotice})
	if err != nil {
		return nil, 0, false, err
	}

	var newItems []json.RawMessage
	totalReplaced := 0
	for index, item := range items {
		rewritten, replaced, unsupported, err := rewriteToolOutputImagesInItem(item, noticePart)
		if err != nil {
			return nil, 0, false, err
		}
		if unsupported {
			return request, 0, false, nil
		}
		if replaced == 0 {
			continue
		}
		if newItems == nil {
			newItems = append([]json.RawMessage(nil), items...)
		}
		newItems[index] = rewritten
		totalReplaced += replaced
	}
	if totalReplaced == 0 {
		return request, 0, false, nil
	}
	encodedInput, err := encodeJSONArray(newItems)
	if err != nil {
		return nil, 0, false, err
	}
	newFields := append([]rawObjectField(nil), fields...)
	newFields[inputIndex].value = encodedInput
	encodedRequest, err := encodeJSONObject(newFields)
	if err != nil {
		return nil, 0, false, err
	}
	return encodedRequest, totalReplaced, true, nil
}

func rewriteToolOutputImagesInItem(item json.RawMessage, noticePart json.RawMessage) (json.RawMessage, int, bool, error) {
	trimmed := bytes.TrimSpace(item)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		unsupported, err := containsInputImage(trimmed)
		return item, 0, unsupported, err
	}
	itemFields, err := decodeValidJSONObject(trimmed)
	if err != nil {
		return nil, 0, false, err
	}
	typeRaw, hasType := rawField(itemFields, "type")
	if !hasType || !isJSONString(typeRaw, "function_call_output") {
		unsupported, err := containsInputImageInFields(itemFields)
		return item, 0, unsupported, err
	}

	outputIndex := -1
	for index, field := range itemFields {
		if field.key == "output" {
			outputIndex = index
			continue
		}
		unsupported, err := containsInputImage(field.value)
		if err != nil {
			return nil, 0, false, err
		}
		if unsupported {
			return item, 0, true, nil
		}
	}
	if outputIndex < 0 {
		return item, 0, false, nil
	}

	trimmedOutput := bytes.TrimSpace(itemFields[outputIndex].value)
	if len(trimmedOutput) == 0 || trimmedOutput[0] != '[' {
		unsupported, err := containsInputImage(trimmedOutput)
		return item, 0, unsupported, err
	}
	parts, err := decodeJSONArray(trimmedOutput)
	if err != nil {
		return nil, 0, false, fmt.Errorf("decode function_call_output output array: %w", err)
	}

	var newParts []json.RawMessage
	replaced := 0
	for index, part := range parts {
		trimmedPart := bytes.TrimSpace(part)
		if len(trimmedPart) > 0 && trimmedPart[0] == '{' {
			partFields, err := decodeValidJSONObject(trimmedPart)
			if err != nil {
				return nil, 0, false, err
			}
			if partType, ok := rawField(partFields, "type"); ok && isJSONString(partType, "input_image") {
				if newParts == nil {
					newParts = append([]json.RawMessage(nil), parts...)
				}
				newParts[index] = noticePart
				replaced++
				continue
			}
			unsupported, err := containsInputImageInFields(partFields)
			if err != nil {
				return nil, 0, false, err
			}
			if unsupported {
				return item, 0, true, nil
			}
			continue
		}
		unsupported, err := containsInputImage(trimmedPart)
		if err != nil {
			return nil, 0, false, err
		}
		if unsupported {
			return item, 0, true, nil
		}
	}
	if replaced == 0 {
		return item, 0, false, nil
	}
	encodedOutput, err := encodeJSONArray(newParts)
	if err != nil {
		return nil, 0, false, err
	}
	newItemFields := append([]rawObjectField(nil), itemFields...)
	newItemFields[outputIndex].value = encodedOutput
	encodedItem, err := encodeJSONObject(newItemFields)
	if err != nil {
		return nil, 0, false, err
	}
	return encodedItem, replaced, false, nil
}

func containsInputImageInFields(fields []rawObjectField) (bool, error) {
	if typeRaw, ok := rawField(fields, "type"); ok && isJSONString(typeRaw, "input_image") {
		return true, nil
	}
	for _, field := range fields {
		found, err := containsInputImage(field.value)
		if err != nil || found {
			return found, err
		}
	}
	return false, nil
}

func containsInputImage(raw []byte) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false, nil
	}
	switch trimmed[0] {
	case '{':
		fields, err := decodeValidJSONObject(trimmed)
		if err != nil {
			return false, err
		}
		return containsInputImageInFields(fields)
	case '[':
		elements, err := decodeJSONArray(trimmed)
		if err != nil {
			return false, err
		}
		for _, element := range elements {
			found, err := containsInputImage(element)
			if err != nil || found {
				return found, err
			}
		}
		return false, nil
	default:
		return false, nil
	}
}

func decodeJSONArray(raw []byte) ([]json.RawMessage, error) {
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil {
		return nil, err
	}
	return elements, nil
}

func encodeJSONArray(elements []json.RawMessage) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('[')
	for index, element := range elements {
		if index > 0 {
			out.WriteByte(',')
		}
		trimmed := bytes.TrimSpace(element)
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("array element %d does not contain valid JSON", index)
		}
		out.Write(trimmed)
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}

func isJSONString(raw json.RawMessage, want string) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return false
	}
	var got string
	return json.Unmarshal(trimmed, &got) == nil && got == want
}
