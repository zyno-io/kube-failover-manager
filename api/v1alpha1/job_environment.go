package v1alpha1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Environment decodes both supported manifest forms while preserving the
// original YAML shape when the profile is read back.
func (j *JobAction) Environment() ([]EnvVar, error) {
	if j.Env == nil {
		return nil, nil
	}
	raw := bytes.TrimSpace(j.Env.Raw)
	var env []EnvVar
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		return nil, nil
	case raw[0] == '{':
		var values map[string]*string
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, fmt.Errorf("job env map values must be strings")
		}
		for _, name := range slices.Sorted(maps.Keys(values)) {
			if values[name] == nil {
				return nil, fmt.Errorf("job env map values must be strings")
			}
			env = append(env, EnvVar{Name: name, Value: *values[name]})
		}
	case raw[0] == '[':
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("job env list must contain environment variable entries")
		}
	default:
		return nil, fmt.Errorf("job env requires a string map or a list of environment variable entries")
	}

	if len(env) > 1024 {
		return nil, fmt.Errorf("job env cannot exceed 1024 entries")
	}
	for _, item := range env {
		if len(validation.IsRelaxedEnvVarName(item.Name)) != 0 {
			return nil, fmt.Errorf("job env contains an invalid name")
		}
		if ref := item.ValueFrom; ref != nil {
			if item.Value != "" || (ref.SecretKeyRef == nil) == (ref.ConfigMapKeyRef == nil) {
				return nil, fmt.Errorf("job env reference requires exactly one value source")
			}
			key := ref.SecretKeyRef
			if key == nil {
				key = ref.ConfigMapKeyRef
			}
			if key.Name == "" || key.Key == "" {
				return nil, fmt.Errorf("job env reference requires a name and key")
			}
		}
	}
	return env, nil
}
