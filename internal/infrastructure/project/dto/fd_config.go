package dto

type FDConfigDTO struct {
	Project  ProjectDTO  `yaml:"project"`
	Pipeline PipelineDTO `yaml:"pipeline"`
	Runtime  RuntimeDTO  `yaml:"runtime"`
	// Cloud solo se lee para rechazarlo: el bloque cloud ya no existe (mapper.ErrCloudBlock).
	Cloud any `yaml:"cloud,omitempty"`
}
