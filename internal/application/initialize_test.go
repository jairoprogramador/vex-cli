package application

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	comVos "github.com/jairoprogramador/vex/internal/domain/common/vos"
)

type fakeGit struct{}

func (fakeGit) RemoteURL(context.Context, string) (string, error) {
	return "https://github.com/acme/app.git", nil
}
func (fakeGit) CurrentRef(context.Context, string) (string, error) { return "main", nil }

type fakeInput struct{}

func (fakeInput) Ask(_, defaultValue string) (string, error)        { return defaultValue, nil }
func (fakeInput) AskSelect(string, []string, []string) (int, error) { return 0, nil }

func runInit(t *testing.T, interactive bool) (*stubProjectRepo, error) {
	t.Helper()
	repo := &stubProjectRepo{}
	service := NewInitializeService("app", t.TempDir(), repo, fakeInput{}, nil, fakeGit{})
	return repo, service.Run(context.Background(), interactive)
}

// vex no elige el pipeline: lo indica el equipo. init deja en pipeline.url un texto que dice qué poner.
func TestInit_DejaEnElPipelineElTextoQueDiceQuePoner(t *testing.T) {
	for name, interactive := range map[string]bool{"con -y": false, "preguntando": true} {
		t.Run(name, func(t *testing.T) {
			repo, err := runInit(t, interactive)

			require.NoError(t, err)
			require.NotNil(t, repo.saved)
			assert.Equal(t, comVos.PendingPipelineURL, repo.saved.Pipeline().URL())
			assert.Equal(t, comVos.DefaultPipelineRef, repo.saved.Pipeline().Ref())
			assert.Equal(t, "app", repo.saved.Data().Name())
		})
	}
}

func TestInit_ConProyectoYaCreadoNoLoPisa(t *testing.T) {
	repo := &stubProjectRepo{loaded: newProject(t), existsBool: true}
	service := NewInitializeService("app", t.TempDir(), repo, fakeInput{}, nil, fakeGit{})

	require.ErrorContains(t, service.Run(context.Background(), false), MessageProjectAlreadyExists)
	assert.Zero(t, repo.saveCalls)
}
