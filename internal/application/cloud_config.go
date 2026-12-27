package application

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jairoprogramador/vex/internal/domain/project/aggregates"
	proVos "github.com/jairoprogramador/vex/internal/domain/project/vos"
)

// ErrCloudConfig indica que vexconfig.yaml define variables que vex reserva para las credenciales de nube.
var ErrCloudConfig = errors.New("configuración de nube inválida")

// ValidateCloudConfig impide que runtime.run.envs pise las variables que vex entrega cuando el pipeline pide
// credenciales de nube. reserved son los prefijos que el usuario no puede definir entonces.
func ValidateCloudConfig(project *aggregates.Project, reserved []string) error {
	conflicts := proVos.ReservedEnvNames(project.Runtime().Env(), reserved)
	if len(conflicts) == 0 {
		return nil
	}
	return fmt.Errorf("%w: el pipeline trae su bootstrap de nube, así que las credenciales las entrega vex, pero "+
		"runtime.run.envs define %s.\n→ Quita esas variables de vexconfig.yaml", ErrCloudConfig, strings.Join(conflicts, ", "))
}
