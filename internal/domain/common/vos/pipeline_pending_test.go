package vos

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Lo que `vex init` deja en pipeline.url se puede escribir, pero no se acepta al leer: el error dice qué hacer.
func TestPipeline_ElTextoDeInitNoEsUnPipeline(t *testing.T) {
	pending := PendingPipeline()
	assert.Equal(t, PendingPipelineURL, pending.URL())
	assert.Equal(t, DefaultPipelineRef, pending.Ref())

	_, err := NewPipeline(pending.URL(), pending.Ref())

	require.ErrorIs(t, err, ErrPipelinePending)
	assert.ErrorContains(t, err, "reemplaza el texto de pipeline.url")
}
