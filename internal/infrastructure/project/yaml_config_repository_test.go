package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	comVos "github.com/jairoprogramador/vex/internal/domain/common/vos"
	"github.com/jairoprogramador/vex/internal/domain/project/aggregates"
	proVos "github.com/jairoprogramador/vex/internal/domain/project/vos"
)

// Un vexconfig.yaml antiguo puede traer "mode": ya no existe (local o remoto lo decide la sesión de vex) y al
// guardar desaparece.
func TestSaveWritesNewIDAndDropsMode(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, configFileName)
	original := "project:\n  id: old-id\n  name: demo\n  team: t\n  organization: o\n  url: u\nmode: remote\n"
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	id, _ := proVos.NewProjectID("9d8d4777-5707-43b3-a636-d6f8433b7a34")
	data, err := proVos.NewProjectData("demo", "o", "t", "", "https://github.com/x/y", "main")
	if err != nil {
		t.Fatal(err)
	}
	pipeline, err := comVos.NewPipeline("https://github.com/x/pipe", "main")
	if err != nil {
		t.Fatal(err)
	}
	image, err := comVos.NewImage("local/runtime:v1")
	if err != nil {
		t.Fatal(err)
	}
	project, err := aggregates.NewProject(id, data, pipeline, proVos.NewRuntime(proVos.WithImage(image)))
	if err != nil {
		t.Fatal(err)
	}

	if err := NewYAMLProjectRepository(dir).Save(project); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "mode:") {
		t.Fatalf("mode ya no se escribe:\n%s", got)
	}
	if !strings.Contains(string(got), "9d8d4777-5707-43b3-a636-d6f8433b7a34") {
		t.Fatalf("el id nuevo no se guardó:\n%s", got)
	}
}

const configWithoutMode = `project:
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

// Un vexconfig.yaml con el bloque cloud no se carga: el error dice que se borre.
func TestLoadRechazaElBloqueCloud(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	text := configWithoutMode + "cloud:\n  provider: azure\n  credentials: portal\n"
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := NewYAMLProjectRepository(dir).Load()

	if err == nil || !strings.Contains(err.Error(), `bloque "cloud"`) || !strings.Contains(err.Error(), "bórralo") {
		t.Fatalf("se esperaba el aviso de borrar el bloque cloud, got %v", err)
	}
}

func TestLoadSaveLoadToleraUnModeAntiguo(t *testing.T) {
	t.Parallel()

	for name, mode := range map[string]string{"con mode": "mode: remote\n", "sin mode": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, configFileName)
			if err := os.WriteFile(path, []byte(configWithoutMode+mode), 0o644); err != nil {
				t.Fatal(err)
			}
			repo := NewYAMLProjectRepository(dir)

			loaded, err := repo.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if err := repo.Save(loaded); err != nil {
				t.Fatalf("Save: %v", err)
			}
			if _, err := repo.Load(); err != nil {
				t.Fatalf("Load tras Save: %v", err)
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(got), "cloud:") || strings.Contains(string(got), "mode:") {
				t.Fatalf("no deben escribirse ni cloud ni mode:\n%s", got)
			}
		})
	}
}
