package sessionfs

import (
	"bytes"
	"encoding/json"
	"strings"

	"jad/backend-go/internal/providerprotocol"
)

// modelAPIFields reads api and its settings object from the provider protocol registry.
// A model whose protocol has a translator is validated here so a mistake fails the load
// and jad check, not the first run.
func modelAPIFields(fields map[string]json.RawMessage, path, baseURL string) (string, json.RawMessage, error) {
	api, err := stringField(fields, "api", APIResponses, path)
	if err != nil {
		return "", nil, err
	}
	descriptors := providerprotocol.Descriptors()
	selected, ok := providerprotocol.Lookup(api)
	if !ok {
		return "", nil, configError("%s: api must be %s", path, formatProtocolNames(descriptors))
	}
	var settings json.RawMessage
	for _, descriptor := range descriptors {
		if descriptor.SettingsKey == "" {
			continue
		}
		raw, exists := fields[descriptor.SettingsKey]
		if !exists || string(bytes.TrimSpace(raw)) == "null" {
			continue
		}
		if api != descriptor.API {
			return "", nil, configError("%s: %s needs api %s", path, descriptor.SettingsKey, descriptor.API)
		}
		settings = bytes.TrimSpace(raw)
	}
	if selected.Validate != nil {
		if err := selected.Validate(settings, baseURL); err != nil {
			return "", nil, configError("%s: %s: %s", path, selected.SettingsKey, err.Error())
		}
	}
	return api, settings, nil
}

func formatProtocolNames(descriptors []providerprotocol.Descriptor) string {
	switch len(descriptors) {
	case 0:
		return ""
	case 1:
		return descriptors[0].API
	default:
		names := make([]string, len(descriptors))
		for i, descriptor := range descriptors {
			names[i] = descriptor.API
		}
		return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
	}
}
