package vos

import (
	"errors"
	"net/url"
	"path/filepath"
	"strings"
)

const (
	DefaultPipelineRef = "main"
	// PendingPipelineURL es lo que `vex init` deja en pipeline.url: vex no elige el pipeline, lo indica el equipo.
	PendingPipelineURL = "<coloca aquí la URL del repositorio del pipeline que usa tu equipo>"
)

// ErrPipelinePending: vexconfig.yaml todavía tiene en pipeline.url el texto que dejó `vex init`.
var ErrPipelinePending = errors.New("falta la URL del pipeline: en vexconfig.yaml, reemplaza el texto de pipeline.url " +
	"por la URL del repositorio del pipeline que usa tu equipo")

type Pipeline struct {
	url string
	ref string
}

func NewPipeline(repoURL, ref string) (Pipeline, error) {
	if repoURL == "" {
		return Pipeline{}, errors.New("pipeline url is required")
	}
	if repoURL == PendingPipelineURL {
		return Pipeline{}, ErrPipelinePending
	}

	if ref == "" {
		ref = DefaultPipelineRef
	}

	repoURLConverted := repoURL
	if strings.HasPrefix(repoURL, "git@") && !strings.HasPrefix(repoURL, "ssh://") {
		repoURLConverted = "ssh://" + strings.Replace(repoURL, ":", "/", 1)
	}

	parsedURL, err := url.Parse(repoURLConverted)
	if err != nil {
		return Pipeline{}, errors.New("la URL del repositorio del pipeline no es válida")
	}

	if parsedURL.Scheme == "" {
		return Pipeline{}, errors.New("la URL del repositorio debe tener un esquema (ej: https, ssh)")
	}

	return Pipeline{
		url: repoURL,
		ref: ref,
	}, nil
}

// PendingPipeline es el pipeline de un proyecto recién creado: aún no apunta a ninguno. Solo sirve para escribir
// vexconfig.yaml; al leerlo, NewPipeline lo rechaza con ErrPipelinePending.
func PendingPipeline() Pipeline {
	return Pipeline{url: PendingPipelineURL, ref: DefaultPipelineRef}
}

func (p Pipeline) URL() string {
	return p.url
}

func (p Pipeline) Ref() string {
	return p.ref
}

func (p Pipeline) DirName() string {
	base := filepath.Base(p.url)
	return strings.TrimSuffix(base, ".git")
}
