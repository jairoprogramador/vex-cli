package application

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Bootstrapper es `vex bootstrap`: con sesión de vex conecta la nube con vex (*BootstrapService); sin ella solo
// aplica el bootstrap con la sesión de la nube (*SessionBootstrapService).
type Bootstrapper interface {
	Plan(ctx context.Context, opts BootstrapOptions) (*BootstrapPlan, error)
	Apply(ctx context.Context, plan *BootstrapPlan, acceptance Acceptance) (BootstrapResult, error)
	Check(ctx context.Context, environment string) (CheckReport, error)
}

var (
	_ Bootstrapper = (*BootstrapService)(nil)
	_ Bootstrapper = (*SessionBootstrapService)(nil)
)

// ErrReconnectNeedsVexSession: --reconnect rehace la conexión de vex, y sin sesión de vex no hay ninguna.
var ErrReconnectNeedsVexSession = errors.New(
	"--reconnect rehace la conexión de vex y no has iniciado sesión en vex: sin ella no hay conexión.\n" +
		"→ Para volver a aplicar el bootstrap: vex bootstrap <ambiente>")

// SessionBootstrapService aplica el bootstrap del pipeline solo con la sesión de la nube de quien lo ejecuta. No
// habla con vex: no abre ninguna conexión ni crea ninguna confianza. Después, cada persona ejecuta los pasos con
// su propia sesión y con los permisos que le dé quien administra la nube.
type SessionBootstrapService struct {
	workspace  *Workspace
	bootstraps BootstrapReader
	adapters   CloudAdapters
	catalog    TemplateCatalog
	journal    BootstrapJournal
	notify     Notifier
	now        func() time.Time
}

func NewSessionBootstrapService(
	workspace *Workspace, bootstraps BootstrapReader, adapters CloudAdapters, catalog TemplateCatalog,
	journal BootstrapJournal, notify Notifier,
) *SessionBootstrapService {
	return &SessionBootstrapService{
		workspace: workspace, bootstraps: bootstraps, adapters: adapters, catalog: catalog,
		journal: journal, notify: notify, now: time.Now,
	}
}

// open reúne lo que hace falta sin cambiar nada: el proyecto, el bootstrap del pipeline, su adaptador y la sesión
// de la nube.
func (s *SessionBootstrapService) open(ctx context.Context, environment string, offerLogin func(string) (bool, error)) (*cloudSetup, error) {
	if !ValidEnvironmentName(environment) {
		return nil, fmt.Errorf("%q no es un nombre de ambiente válido (minúsculas, números y guiones)", environment)
	}
	project, err := s.workspace.LoadProject()
	if err != nil {
		return nil, err
	}
	pipeline, err := s.workspace.ClonePipeline(ctx, project)
	if err != nil {
		return nil, err
	}
	bootstrap, err := s.bootstraps.Read(pipeline.Path)
	if err != nil {
		return nil, err
	}
	origin, err := CheckTemplateOrigin(s.catalog, project.Pipeline().URL(), pipeline.Commit, bootstrap)
	if err != nil {
		return nil, err
	}
	adapter, err := s.adapters.Lookup(bootstrap.Manifest.Contract)
	if err != nil {
		return nil, err
	}
	if err := adapter.Bootstrap().ValidateTemplate(bootstrap); err != nil {
		return nil, err
	}
	account, err := cloudAccount(ctx, adapter.Bootstrap(), offerLogin)
	if err != nil {
		return nil, err
	}
	return &cloudSetup{project: project, pipeline: pipeline, bootstrap: bootstrap, origin: origin, adapter: adapter, account: account}, nil
}

// applied lee lo que dejó el bootstrap en el destino de la sesión; nil si ahí aún no está aplicado.
func (s *SessionBootstrapService) applied(ctx context.Context, setup *cloudSetup, environment string) (*ConnectionOutputs, error) {
	outputs, err := setup.adapter.Session().Outputs(ctx,
		sessionRequest(setup.project, setup.account, setup.bootstrap, setup.adapter, environment, ""))
	var missing *BootstrapNotAppliedError
	switch {
	case errors.As(err, &missing):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return &outputs, nil
}

// Plan calcula qué cambiaría el bootstrap en la nube. No cambia nada, salvo registrar los servicios que el
// manifiesto pide.
func (s *SessionBootstrapService) Plan(ctx context.Context, opts BootstrapOptions) (*BootstrapPlan, error) {
	if opts.Reconnect {
		return nil, ErrReconnectNeedsVexSession
	}
	setup, err := s.open(ctx, opts.Environment, opts.OfferLogin)
	if err != nil {
		return nil, err
	}
	project, manifest, provider := setup.project, setup.bootstrap.Manifest, setup.adapter.Bootstrap()
	current, err := s.applied(ctx, setup, opts.Environment)
	if err != nil {
		return nil, err
	}
	region, err := provider.Region(opts.Region, current)
	if err != nil {
		return nil, err
	}
	plan := &BootstrapPlan{
		Environment: opts.Environment, Mode: BootstrapConnect, SessionOnly: true, Contract: manifest.Contract,
		Terms: setup.adapter.Terms(), Account: setup.account.Summary, ProjectName: project.Data().Name(),
		PipelineURL: project.Pipeline().URL(), PipelineCommit: setup.pipeline.Commit,
		Fingerprint: setup.bootstrap.Fingerprint, Origin: setup.origin,
		CloudSteps: manifest.CloudSteps, Providers: manifest.Providers, Region: region,
		project: project, adapter: setup.adapter, pipelineDir: setup.pipeline.Path,
		request: sessionRequest(project, setup.account, setup.bootstrap, setup.adapter, opts.Environment, region),
	}

	if len(manifest.Providers) > 0 {
		s.notify.Info("Registrando los servicios que pide el pipeline (puede tardar unos minutos)…")
		if err := provider.RegisterProviders(ctx, setup.account, manifest.Providers); err != nil {
			return nil, err
		}
	}
	s.notify.Info("Calculando la vista previa…")
	if plan.Preview, err = provider.Preview(ctx, plan.request); err != nil {
		return nil, err
	}
	if current != nil && !plan.Preview.HasChanges() && len(plan.Preview.Unpreviewed()) == 0 {
		plan.Mode = BootstrapUpToDate
	}
	return plan, nil
}

// Apply aplica exactamente lo que se previsualizó en Plan, si se aceptó. Deja constancia local antes y después.
func (s *SessionBootstrapService) Apply(ctx context.Context, plan *BootstrapPlan, acceptance Acceptance) (BootstrapResult, error) {
	started := s.now()
	result := BootstrapResult{Environment: plan.Environment, SessionOnly: true}
	if plan.Mode == BootstrapUpToDate {
		return result, nil
	}
	if err := checkAcceptance(plan, acceptance); err != nil {
		return result, err
	}
	current, err := s.bootstraps.Read(plan.pipelineDir)
	if err != nil {
		return result, fmt.Errorf("%w: %w", ErrBootstrapChanged, err)
	}
	if current.Fingerprint != plan.Fingerprint {
		return result, fmt.Errorf("%w.\n→ No se aplicó nada. Vuelve a ejecutar `vex bootstrap %s`", ErrBootstrapChanged, plan.Environment)
	}
	if err := s.journal.Record(s.record(plan, "accepted")); err != nil {
		return result, fmt.Errorf("guardar la constancia de lo aceptado: %w", err)
	}

	s.notify.Info("Aplicando el bootstrap (puede tardar varios minutos)…")
	_, err = plan.adapter.Bootstrap().Apply(ctx, plan.request, plan.Preview.Seal)
	result.Elapsed = s.now().Sub(started)
	outcome := "applied"
	if err != nil {
		outcome = "not_applied"
	}
	if recordErr := s.journal.Record(s.record(plan, outcome)); recordErr != nil {
		s.notify.Warn("No se pudo guardar la constancia local del resultado: " + recordErr.Error())
	}
	return result, err
}

func (s *SessionBootstrapService) record(plan *BootstrapPlan, outcome string) AcceptanceRecord {
	return AcceptanceRecord{
		At: s.now().UTC(), Action: "bootstrap", Outcome: outcome,
		ProjectID: plan.project.ID().String(), Environment: plan.Environment, Contract: string(plan.Contract),
		Account: plan.Account, PipelineURL: plan.PipelineURL, PipelineCommit: plan.PipelineCommit,
		Fingerprint: plan.Fingerprint, Region: plan.Region,
		ElevatedGrants: plan.Preview.ElevatedGrants(), Unpreviewed: len(plan.Preview.Unpreviewed()),
	}
}

// Check audita, sin cambiar nada, que el bootstrap del ambiente esté aplicado en el destino de la sesión de la
// nube y que volver a aplicarlo no cambiaría nada. Devuelve el informe aunque haya fallos.
func (s *SessionBootstrapService) Check(ctx context.Context, environment string) (CheckReport, error) {
	setup, err := s.open(ctx, environment, nil)
	if err != nil {
		return CheckReport{}, err
	}
	report := CheckReport{
		Environment: environment, Contract: setup.bootstrap.Manifest.Contract, Account: setup.account.Summary, SessionOnly: true,
	}
	current, err := s.applied(ctx, setup, environment)
	if err != nil {
		return CheckReport{}, err
	}
	report.add(current != nil,
		"El bootstrap está aplicado en el destino de tu sesión de la nube",
		"El bootstrap no está aplicado en el destino de tu sesión de la nube. Ejecuta `vex bootstrap "+environment+"`")
	if current == nil {
		return report, nil
	}

	provider := setup.adapter.Bootstrap()
	region, err := provider.Region("", current)
	if err != nil {
		report.add(false, "", "No se puede saber dónde se aplicó el bootstrap: "+err.Error())
		return report, nil
	}
	preview, err := provider.Preview(ctx,
		sessionRequest(setup.project, setup.account, setup.bootstrap, setup.adapter, environment, region))
	switch {
	case err != nil:
		report.add(false, "", "No se pudo calcular la vista previa: "+err.Error())
	case preview.HasChanges():
		report.add(false, "", fmt.Sprintf("Lo que hay en la nube ya no es lo que deja el bootstrap (%s). "+
			"Ejecuta `vex bootstrap %s` para ver los cambios y decidir", summarizeChanges(preview), environment))
	default:
		report.add(true, "Volver a aplicar el bootstrap no cambiaría nada", "")
	}
	return report, ctx.Err()
}
