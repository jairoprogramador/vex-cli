package application

import (
	"context"
	"errors"
	"fmt"

	comPor "github.com/jairoprogramador/vex/internal/domain/common/ports"
	comVos "github.com/jairoprogramador/vex/internal/domain/common/vos"

	proAgg "github.com/jairoprogramador/vex/internal/domain/project/aggregates"
	proPor "github.com/jairoprogramador/vex/internal/domain/project/ports"
	proVos "github.com/jairoprogramador/vex/internal/domain/project/vos"
)

const MessageProjectAlreadyExists = "project already initialized, vexconfig.yaml exists"

// InitializeService crea vexconfig.yaml. No elige pipeline: deja en pipeline.url un texto que dice qué poner ahí,
// porque el pipeline lo indica el equipo.
type InitializeService struct {
	projectRepository proPor.ProjectRepository
	inputService      comPor.UserInputService
	versionService    proPor.Version
	gitInfo           proPor.GitInfo
	projectPath       string
	projectName       string
}

func NewInitializeService(
	projectName string,
	projectPath string,
	repository proPor.ProjectRepository,
	inputSvc comPor.UserInputService,
	versionSvc proPor.Version,
	gitInfo proPor.GitInfo,
) *InitializeService {
	return &InitializeService{
		projectRepository: repository,
		inputService:      inputSvc,
		versionService:    versionSvc,
		gitInfo:           gitInfo,
		projectName:       projectName,
		projectPath:       projectPath,
	}
}

func (s *InitializeService) Run(ctx context.Context, interactive bool) error {
	exists, err := s.projectRepository.Exists()
	if err != nil {
		return err
	}
	if exists {
		if _, err := s.projectRepository.Load(); err != nil {
			return err
		}
		return errors.New(MessageProjectAlreadyExists)
	}

	url, ref := s.detectGitInfo(ctx)

	var project *proAgg.Project
	if interactive {
		project, err = s.createProjectFromUserInput(url, ref)
		if err != nil {
			return err
		}
	} else {
		project, err = s.createDefaultProject(url, ref)
		if err != nil {
			return err
		}
	}

	return s.projectRepository.Save(project)
}

func (s *InitializeService) detectGitInfo(ctx context.Context) (url, ref string) {
	url, err := s.gitInfo.RemoteURL(ctx, s.projectPath)
	if err != nil {
		fmt.Println("Warning: could not detect git remote 'origin':", err)
		url = ""
	}

	ref, err = s.gitInfo.CurrentRef(ctx, s.projectPath)
	if err != nil {
		fmt.Println("Warning: could not detect current git branch:", err)
		ref = ""
	}
	return url, ref
}

func (s *InitializeService) createProjectFromUserInput(defaultURL, defaultRef string) (*proAgg.Project, error) {
	name, err := s.inputService.Ask("Project Name", s.projectName)
	if err != nil {
		return nil, err
	}
	team, err := s.inputService.Ask("Project Team", proVos.DefaultProjectTeam)
	if err != nil {
		return nil, err
	}
	org, err := s.inputService.Ask("Project Organization", proVos.DefaultProjectOrganization)
	if err != nil {
		return nil, err
	}
	url, err := s.inputService.Ask("Project Repository URL", defaultURL)
	if err != nil {
		return nil, err
	}
	ref, err := s.inputService.Ask("Project Repository Ref", defaultRef)
	if err != nil {
		return nil, err
	}

	projectData, err := proVos.NewProjectData(name, org, team, "", url, ref)
	if err != nil {
		return nil, err
	}

	return newPendingProject(projectData)
}

func (s *InitializeService) createDefaultProject(url, ref string) (*proAgg.Project, error) {
	projectData, err := proVos.NewProjectData(
		s.projectName, proVos.DefaultProjectOrganization, proVos.DefaultProjectTeam, "", url, ref)
	if err != nil {
		return nil, err
	}
	return newPendingProject(projectData)
}

// newPendingProject arma el proyecto recién creado: imagen de runtime por defecto y el pipeline por indicar.
func newPendingProject(data proVos.ProjectData) (*proAgg.Project, error) {
	image, err := comVos.NewImage("")
	if err != nil {
		return nil, err
	}
	projectID, err := proVos.NewRandomProjectID()
	if err != nil {
		return nil, err
	}
	return proAgg.NewProject(projectID, data, comVos.PendingPipeline(), proVos.NewRuntime(proVos.WithImage(image)))
}
