package cmd

import (
	"fmt"

	"github.com/jairoprogramador/vex/internal/infrastructure/factories"
	"github.com/spf13/cobra"
)

var nonInteractive bool

// initNextStep es lo que queda por hacer tras `vex init`: vex no elige el pipeline.
const initNextStep = "Se creó vexconfig.yaml. Antes de ejecutar nada, abre el archivo y reemplaza el texto de pipeline.url por la\n" +
	"URL del repositorio del pipeline que usa tu equipo (y pipeline.ref, si no es main)."

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "Prepara un proyecto nuevo (crea vexconfig.yaml)",
	RunE: func(cmd *cobra.Command, args []string) error {
		factory := factories.NewServiceFactory()

		initService, err := factory.BuildInitialize()
		if err != nil {
			return err
		}
		if err := initService.Run(cmd.Context(), !nonInteractive); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), initNextStep)
		return nil
	},
}

func init() {
	initCmd.Flags().BoolVarP(&nonInteractive, "yes", "y", false, "Use default values without prompting for input.")
}
