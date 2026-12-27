package mapper

import (
	"errors"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/jairoprogramador/vex/internal/infrastructure/project/dto"
)

const baseConfig = `project:
  id: 9d8d4777-5707-43b3-a636-d6f8433b7a34
  name: demo
  team: t
  organization: o
  url: https://github.com/x/y
  ref: main
pipeline:
  url: https://github.com/x/pipe
  ref: main
runtime:
  image: local/runtime:v1
`

func parseConfig(t *testing.T, text string) dto.FDConfigDTO {
	t.Helper()
	var config dto.FDConfigDTO
	if err := yaml.Unmarshal([]byte(text), &config); err != nil {
		t.Fatalf("yaml: %v", err)
	}
	return config
}

func TestToDomainSinCloud(t *testing.T) {
	t.Parallel()

	project, err := ToDomain(parseConfig(t, baseConfig))
	if err != nil {
		t.Fatalf("ToDomain: %v", err)
	}
	if ToDto(project).Cloud != nil {
		t.Fatal("ToDto no debe escribir el bloque cloud")
	}
}

// El bloque cloud ya no existe: la nube y las credenciales las dice el pipeline. Un archivo que lo traiga se
// rechaza diciendo que se borre, en vez de ignorarlo en silencio.
func TestToDomainRechazaElBloqueCloud(t *testing.T) {
	t.Parallel()

	for name, block := range map[string]string{
		"portal": "cloud:\n  provider: azure\n  credentials: portal\n",
		"env":    "cloud:\n  credentials: env\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := ToDomain(parseConfig(t, baseConfig+block)); !errors.Is(err, ErrCloudBlock) {
				t.Fatalf("se esperaba ErrCloudBlock, got %v", err)
			}
		})
	}
}
