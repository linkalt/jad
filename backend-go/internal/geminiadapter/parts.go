package geminiadapter

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// responsesPart is one Responses content part. Fields the adapter does not read (for
// example an image's detail hint) are ignored.
type responsesPart struct {
	Type     string  `json:"type"`
	Text     *string `json:"text"`
	Refusal  *string `json:"refusal"`
	ImageURL *string `json:"image_url"`
	FileID   string  `json:"file_id"`
}

// imageMimeTypes are the image MIME types of the Interactions ImageContent schema.
var imageMimeTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/webp": true, "image/heic": true,
	"image/heif": true, "image/gif": true, "image/bmp": true, "image/tiff": true,
}

// convertContent converts a message content or a tool output list: a string or an array of
// parts. Empty text is dropped. Images are converted only when allowImages is set.
func convertContent(param string, raw json.RawMessage, allowImages bool) ([]Content, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, badInput(param, "content is required")
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, badInput(param, "content is not a valid string")
		}
		return textContents(text), nil
	}
	var parts []responsesPart
	if trimmed[0] != '[' || json.Unmarshal(trimmed, &parts) != nil {
		return nil, badInput(param, "content must be a string or an array of content parts")
	}
	contents := make([]Content, 0, len(parts))
	for index := range parts {
		partParam := fmt.Sprintf("%s[%d]", param, index)
		part := &parts[index]
		switch part.Type {
		case "input_text", "output_text", "text":
			if part.Text == nil {
				return nil, badInput(partParam, "%s part needs text", part.Type)
			}
			contents = append(contents, textContents(*part.Text)...)
		case "refusal":
			if part.Refusal == nil {
				return nil, badInput(partParam, "refusal part needs refusal text")
			}
			contents = append(contents, textContents(*part.Refusal)...)
		case "input_image":
			if !allowImages {
				return nil, unsupportedInput(partParam, "input_image is only supported in user messages and tool outputs")
			}
			image, err := imageContent(partParam, part)
			if err != nil {
				return nil, err
			}
			contents = append(contents, image)
		default:
			return nil, unsupportedInput(partParam, "content part type %s is not supported", quoted(part.Type))
		}
	}
	return contents, nil
}

func textContents(text string) []Content {
	if text == "" {
		return nil
	}
	return []Content{{Type: "text", Text: text}}
}

// imageContent converts an input_image: an inline base64 data URL, or an http(s) URL kept
// as a reference. The adapter never fetches the URL.
func imageContent(param string, part *responsesPart) (Content, error) {
	if part.ImageURL == nil || *part.ImageURL == "" {
		if part.FileID != "" {
			return Content{}, unsupportedInput(param, "file_id images are not supported, send image_url")
		}
		return Content{}, badInput(param, "input_image needs image_url")
	}
	value := *part.ImageURL
	if rest, isData := strings.CutPrefix(value, "data:"); isData {
		header, data, found := strings.Cut(rest, ",")
		if !found {
			return Content{}, badInput(param, "image data URL has no data")
		}
		fields := strings.Split(header, ";")
		mimeType := strings.ToLower(strings.TrimSpace(fields[0]))
		if len(fields) < 2 || fields[len(fields)-1] != "base64" {
			return Content{}, badInput(param, "image data URL must be base64 encoded")
		}
		if !imageMimeTypes[mimeType] {
			return Content{}, unsupportedInput(param, "image media type %s is not supported", quoted(mimeType))
		}
		if data == "" || !validBase64(data) {
			return Content{}, badInput(param, "image data is not valid base64")
		}
		return Content{Type: "image", Data: data, MimeType: mimeType}, nil
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return Content{}, badInput(param, "image_url must be a base64 data URL or an http(s) URL without credentials")
	}
	return Content{Type: "image", URI: value}, nil
}

// validBase64 reports whether data is standard padded base64 without line breaks (the
// decoder would skip them, but the API field is one unbroken string), without holding a
// decoded copy.
func validBase64(data string) bool {
	if strings.ContainsAny(data, "\r\n") {
		return false
	}
	_, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
	return err == nil
}

// convertResult converts a function_call_output "output" to a function_result result: a
// string stays a literal string (even when it looks like JSON), a part list becomes a
// Content list, an object is sent as the object it is. An empty part list is an empty
// string.
func convertResult(param string, raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, badInput(param, "output is required")
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, badInput(param, "output is not a valid string")
		}
		return json.Marshal(text)
	case '[':
		contents, err := convertContent(param, trimmed, true)
		if err != nil {
			return nil, err
		}
		if len(contents) == 0 {
			return json.RawMessage(`""`), nil
		}
		return json.Marshal(contents)
	case '{':
		var compact bytes.Buffer
		if err := json.Compact(&compact, trimmed); err != nil {
			return nil, badInput(param, "output is not valid JSON")
		}
		return compact.Bytes(), nil
	}
	return nil, badInput(param, "output must be a string, an array of content parts or an object")
}

// resultContents is a function_result result as message content, for a result whose call
// is not in the input: a string is its text, a list is its blocks, an object is its JSON.
func resultContents(result json.RawMessage) []Content {
	switch result[0] {
	case '"':
		var text string
		_ = json.Unmarshal(result, &text)
		return textContents(text)
	case '[':
		var contents []Content
		_ = json.Unmarshal(result, &contents)
		return contents
	}
	return textContents(string(result))
}
