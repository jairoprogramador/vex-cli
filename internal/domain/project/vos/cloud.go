package vos

import "strings"

// NeutralReservedEnvPrefixes son los prefijos reservados comunes a todas las nubes; los de cada nube los
// aporta su adaptador.
var NeutralReservedEnvPrefixes = []string{"VEX_CLOUD_", "VEX_BOOTSTRAP_"}

// ReservedEnvNames devuelve, en su orden, los nombres de envs que empiezan por alguno de los prefijos reservados:
// son las variables que vex entrega cuando el pipeline pide credenciales de nube, y el usuario no puede pisarlas.
func ReservedEnvNames(envs []EnvVar, reservedPrefixes []string) []string {
	var reserved []string
	for _, env := range envs {
		if hasAnyPrefix(env.Name(), reservedPrefixes) {
			reserved = append(reserved, env.Name())
		}
	}
	return reserved
}

func hasAnyPrefix(name string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
