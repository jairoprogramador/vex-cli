package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/jairoprogramador/vex/internal/application"
	"github.com/jairoprogramador/vex/internal/infrastructure/console"
	"github.com/jairoprogramador/vex/internal/infrastructure/factories"
)

// bootstrapService es lo que `vex bootstrap` necesita de la aplicación.
type bootstrapService interface {
	Plan(ctx context.Context, opts application.BootstrapOptions) (*application.BootstrapPlan, error)
	Apply(ctx context.Context, plan *application.BootstrapPlan, acceptance application.Acceptance) (application.BootstrapResult, error)
	Check(ctx context.Context, environment string) (application.CheckReport, error)
}

// acceptor pregunta a la persona. Aceptar permisos en la nube no tiene modo desatendido.
type acceptor interface {
	Interactive() bool
	Confirm(question string) (bool, error)
	ConfirmTyped(question, expected string) (string, error)
}

// Los tests reemplazan el servicio y a quien responde.
var (
	newBootstrapService = func() (bootstrapService, error) { return factories.NewServiceFactory().BuildBootstrapService() }

	newAcceptor = func() acceptor { return console.NewConfirmer(os.Stdin, os.Stderr) }
)

var errBootstrapNeedsTerminal = errors.New(
	"vex bootstrap aplica permisos en tu nube y alguien tiene que revisarlos: ejecútalo en una terminal interactiva " +
		"(no hay modo desatendido)\n→ Para auditar sin cambiar nada: vex bootstrap <ambiente> --check")

var (
	bootstrapLocation  string
	bootstrapCheck     bool
	bootstrapReconnect bool
)

var bootstrapCmd = &cobra.Command{
	Use:   "bootstrap <ambiente>",
	Short: "Aplica en tu nube el bootstrap del pipeline para un ambiente (y, con sesión de vex, la conecta con vex)",
	Long: `Prepara la nube de un ambiente con tu propia sesión de la nube. La nube la decide el pipeline
(bootstrap/<nube>/); si no tienes una sesión abierta, vex te ofrece abrirla. Tu sesión no sale de tu equipo.

Qué hace, en orden:
  1. Lee el bootstrap del pipeline (bootstrap/<nube>/) en el commit configurado y comprueba que no cree confianzas,
     no ejecute scripts y no traiga plantillas de fuera.
  2. Te muestra con qué cuenta, sobre qué destino, para qué proyecto y qué cambiaría, con los permisos como
     «identidad → rol → ámbito». No aplica nada sin tu confirmación; los permisos resaltados (los que dan control
     sobre permisos o alcanzan más que el ámbito del proyecto, los que son para una identidad o sobre algo que el
     bootstrap no crea, y los indeterminados) y lo que la nube no supo previsualizar se aceptan tecleando el nombre
     del ambiente. En Azure se resaltan Owner, User Access Administrator, Role Based Access Control Administrator y
     el ámbito de suscripción.
  3. Aplica la plantilla.

Sin sesión de vex termina ahí: vex no guarda nada ni crea ninguna confianza. Quien ejecute después los pasos lo
hace con su propia sesión de la nube y con los permisos que le dé quien la administra.

Con sesión de vex (vex login) además conecta la nube con vex:
  4. Comprueba que la identidad de despliegue es la que creó el bootstrap y que no tiene más permisos que los que
     viste; si los tiene, te los muestra y solo sigue si los aceptas por escrito.
  5. Crea la confianza de vex sobre esa identidad (en Azure, la credencial federada «vex-oidc») y espera a que el
     portal verifique la conexión canjeando un token real.
Volver a ejecutarlo retoma lo que quedó a medias. Si el bootstrap del pipeline cambió, reconecta: la conexión
anterior sigue activa en el portal hasta que la nueva se verifica.

Con --check no cambia nada: audita punto por punto lo aplicado (y, con sesión de vex, la conexión) y sale con error
si algo no está como quedó.`,
	Example: "  vex bootstrap sand --location eastus2   # eastus2 es una región de Azure\n  vex bootstrap sand --check",
	Args:    environmentArg("vex bootstrap <ambiente>"),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runCloudCommand(cmd, func(ctx context.Context, views *console.Views) error {
			service, err := newBootstrapService()
			if err != nil {
				return err
			}
			if bootstrapCheck {
				return runBootstrapCheck(ctx, service, views, args[0])
			}
			return runBootstrap(ctx, cmd, service, views, application.BootstrapOptions{
				Environment: args[0], Region: bootstrapLocation, Reconnect: bootstrapReconnect,
			})
		})
	},
}

func runBootstrap(
	ctx context.Context, cmd *cobra.Command, service bootstrapService, views *console.Views, opts application.BootstrapOptions,
) error {
	answers := newAcceptor()
	// Antes de abrir nada en el portal o en la nube: sin nadie que revise, no se empieza.
	if !answers.Interactive() {
		return errBootstrapNeedsTerminal
	}
	opts.OfferLogin = func(command string) (bool, error) {
		return answers.Confirm(fmt.Sprintf("No hay una sesión de la nube en este equipo. ¿Abrirla ahora con `%s`?", command))
	}
	plan, err := service.Plan(ctx, opts)
	if err != nil {
		return err
	}
	views.BootstrapPlan(plan)

	acceptance := application.Acceptance{}
	if plan.NeedsAcceptance() {
		accepted, err := askAcceptance(answers, plan, &acceptance)
		if err != nil {
			return err
		}
		if !accepted {
			notApplied := "No se aplicó nada."
			if !plan.SessionOnly {
				notApplied += " La conexión abierta en el portal vence sola en 30 minutos."
			}
			fmt.Fprintln(cmd.ErrOrStderr(), notApplied)
			return nil
		}
	}
	// Con la plantilla aplicada y antes de crear la confianza, vex puede encontrar que la identidad de despliegue
	// trae permisos que nadie vio: se enseñan y solo se aceptan por escrito.
	acceptance.ConfirmExposure = func(grants []application.PlannedGrant) (string, error) {
		views.TrustExposure(plan.Environment, grants)
		return answers.ConfirmTyped("Estos permisos no estaban en lo que aceptaste.", plan.Environment)
	}
	result, err := service.Apply(ctx, plan, acceptance)
	if err != nil {
		return err
	}
	if plan.Mode != application.BootstrapUpToDate {
		views.BootstrapDone(result)
	}
	return nil
}

// askAcceptance pide la confirmación que el plan exige: escrita si hay permisos resaltados, sí/no en otro caso.
func askAcceptance(answers acceptor, plan *application.BootstrapPlan, acceptance *application.Acceptance) (bool, error) {
	if expected := plan.TypedConfirmation(); expected != "" {
		typed, err := answers.ConfirmTyped("Este bootstrap incluye permisos resaltados o recursos sin vista previa.", expected)
		if err != nil {
			return false, err
		}
		acceptance.Typed = typed
		return typed == expected, nil
	}
	confirmed, err := answers.Confirm("¿Aplicar este bootstrap en tu nube?")
	acceptance.Confirmed = confirmed
	return confirmed, err
}

func runBootstrapCheck(ctx context.Context, service bootstrapService, views *console.Views, environment string) error {
	report, err := service.Check(ctx, environment)
	if err != nil {
		return err
	}
	views.CheckReport(report)
	if report.Failed() {
		return application.ErrCheckFoundProblems
	}
	return nil
}

// runCloudCommand ejecuta un comando que administra la conexión de nube: Ctrl+C lo cancela y los errores salen
// con el formato de la CLI. No depende del modo de ejecución: no habla con el motor.
func runCloudCommand(cmd *cobra.Command, run func(ctx context.Context, views *console.Views) error) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, console.NewViews(cmd.OutOrStdout())); err != nil {
		reportLocalError(cmd, err)
		return err
	}
	return nil
}

func init() {
	bootstrapCmd.Flags().StringVar(&bootstrapLocation, "location", "",
		"Región de la nube donde aplicar (por ejemplo, eastus2 en Azure). Obligatoria la primera vez; después se usa la de lo ya aplicado.")
	bootstrapCmd.Flags().BoolVar(&bootstrapCheck, "check", false,
		"Solo audita, sin cambiar nada: que el bootstrap esté aplicado y no cambiaría nada; con sesión de vex, también la confianza, la huella y el canje.")
	bootstrapCmd.Flags().BoolVar(&bootstrapReconnect, "reconnect", false,
		"Solo con sesión de vex: rehace la conexión aunque el bootstrap no haya cambiado (la anterior sigue activa hasta que la nueva se verifica).")
	bootstrapCmd.MarkFlagsMutuallyExclusive("check", "reconnect")
	bootstrapCmd.MarkFlagsMutuallyExclusive("check", "location")

	vexCmd.AddCommand(bootstrapCmd)
}
