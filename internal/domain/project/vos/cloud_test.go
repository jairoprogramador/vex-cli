package vos

import (
	"reflect"
	"testing"
)

func TestReservedEnvNames(t *testing.T) {
	t.Parallel()

	envs := mustEnvVars(t, "MI_VAR", "VEX_BOOTSTRAP_X", "ARM_CLIENT_SECRET", "VEX_CLOUD_CONTRACT")

	cases := []struct {
		name     string
		prefixes []string
		want     []string
	}{
		{"solo neutrales", NeutralReservedEnvPrefixes, []string{"VEX_BOOTSTRAP_X", "VEX_CLOUD_CONTRACT"}},
		{"con los del adaptador", append([]string{"ARM_"}, NeutralReservedEnvPrefixes...),
			[]string{"VEX_BOOTSTRAP_X", "ARM_CLIENT_SECRET", "VEX_CLOUD_CONTRACT"}},
		{"sin prefijos", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := ReservedEnvNames(envs, c.prefixes); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}

	if got := ReservedEnvNames(mustEnvVars(t, "MI_VAR"), NeutralReservedEnvPrefixes); len(got) != 0 {
		t.Fatalf("una variable normal no está reservada: %v", got)
	}
}

func mustEnvVars(t *testing.T, names ...string) []EnvVar {
	t.Helper()
	envs := make([]EnvVar, 0, len(names))
	for _, name := range names {
		env, err := NewEnvVar(name, "valor")
		if err != nil {
			t.Fatalf("NewEnvVar(%q): %v", name, err)
		}
		envs = append(envs, env)
	}
	return envs
}
