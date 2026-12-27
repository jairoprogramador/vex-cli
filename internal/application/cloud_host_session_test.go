package application

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jairoprogramador/vex/internal/domain/project/aggregates"
)

// fakeSessionProvider es la sesión de la nube inventada: dice qué dejó el bootstrap y entrega una sesión falsa.
type fakeSessionProvider struct {
	outputs    ConnectionOutputs
	outputsErr error
	requests   []BootstrapRequest
	host       *fakeHostSession
	openErr    error
	opened     []ConnectionOutputs
}

func (f *fakeSessionProvider) Outputs(_ context.Context, req BootstrapRequest) (ConnectionOutputs, error) {
	f.requests = append(f.requests, req)
	return f.outputs, f.outputsErr
}

func (f *fakeSessionProvider) Open(_ context.Context, outputs ConnectionOutputs, _ func(string)) (HostSession, error) {
	f.opened = append(f.opened, outputs)
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.host, nil
}

type fakeHostSession struct {
	env    map[string]string
	allows []bool
	closes int
}

func (f *fakeHostSession) Env() map[string]string { return f.env }
func (f *fakeHostSession) Allow(open bool)        { f.allows = append(f.allows, open) }
func (f *fakeHostSession) Close() error           { f.closes++; return nil }

// sessionRig arma el camino sin sesión de vex sobre la nube inventada.
type sessionRig struct {
	log        []string
	provider   *fakeBootstrapProvider
	session    *fakeSessionProvider
	bootstraps *fakeBootstraps
	notify     *fakePresenter
	adapters   CloudAdapters
	project    *aggregates.Project
	preparer   *SessionPreparer
	logins     []string
}

func newSessionRig(t *testing.T, opts ...projectOption) *sessionRig {
	t.Helper()
	r := &sessionRig{project: newProject(t, opts...), notify: &fakePresenter{}}
	r.provider = &fakeBootstrapProvider{
		log:     &r.log,
		account: CloudAccount{Summary: []LabeledValue{{Label: "Cuenta", Value: "ana"}}, Target: cloudTarget()},
		preview: BootstrapPreview{Seal: "sello-1", Changes: []PlannedChange{{Action: ChangeCreate, Kind: "grupo", Name: "rg"}}},
		outputs: connectionOutputs(),
	}
	r.session = &fakeSessionProvider{
		outputs: connectionOutputs(),
		host:    &fakeHostSession{env: map[string]string{"NUBE_PUERTA": "http://equipo/secreto"}},
	}
	r.bootstraps = &fakeBootstraps{bootstrap: PipelineBootstrap{
		Cloud: "nube", Fingerprint: testFingerprint,
		Manifest: BootstrapManifest{Contract: "nube/v1", Template: "main.json", Providers: []string{"Nube.Red"}, CloudSteps: []string{"supply", "deploy"}},
	}}
	r.adapters = NewCloudAdapters(fakeCloudAdapter{contract: "nube/v1", bootstrap: r.provider, session: r.session})
	r.preparer = NewSessionPreparer(r.bootstraps, r.adapters, r.notify).WithTemplateCatalog(signedCatalog()).
		WithLoginOffer(func(command string) (bool, error) {
			r.logins = append(r.logins, command)
			return true, nil
		})
	return r
}

func (r *sessionRig) prepare(ctx context.Context) (CloudPlan, error) {
	prep, err := r.preparer.begin(ctx, r.project, nil)
	if err != nil {
		return CloudPlan{}, err
	}
	defer prep.Close()
	return prep.Ready(ctx, Source{Path: "/cache/pipe.git", Commit: "c1"}, "sand")
}

func (r *sessionRig) operationName() string {
	id := r.project.ID().String()
	return BootstrapOperationName(ProjectSlug(r.project.Data().Name(), id), "sand", testOperationNameLimit)
}

func TestSessionPreparer_LeeDeLaNubeLoQueDejoElBootstrap(t *testing.T) {
	r := newSessionRig(t)

	plan, err := r.prepare(context.Background())

	require.NoError(t, err)
	assert.True(t, plan.GivesCredentials())
	assert.Empty(t, plan.Connection.ConnectionID, "sin sesión de vex no hay conexión en el portal")
	assert.Equal(t, connectionOutputs(), *plan.Connection.Outputs)
	assert.Equal(t, []string{"supply", "deploy"}, plan.Bootstrap.Manifest.CloudSteps)
	require.Len(t, r.session.requests, 1)
	assert.Equal(t, r.operationName(), r.session.requests[0].Name, "el mismo nombre con el que `vex bootstrap` lo aplicó")
	assert.Equal(t, cloudTarget(), r.session.requests[0].Account.Target, "se busca en el destino de la sesión de la persona")
	assert.NotEmpty(t, CloudExecutionContext(plan), "el motor distingue este destino de cualquier otro")
	assert.Empty(t, r.logins, "con sesión abierta no se abre otra")
}

func TestSessionPreparer_SinSesionDeLaNube(t *testing.T) {
	t.Run("se abre el inicio de sesión y se sigue", func(t *testing.T) {
		r := newSessionRig(t)
		r.provider.accountErr = &NoCloudSessionError{Cloud: "Nube", Command: "nube login"}

		_, err := r.prepare(context.Background())

		require.NoError(t, err)
		assert.Equal(t, []string{"nube login"}, r.logins)
		assert.Equal(t, []string{"account", "login", "account"}, r.log)
	})
	t.Run("si nadie puede abrirla, el error dice qué ejecutar", func(t *testing.T) {
		r := newSessionRig(t)
		r.provider.accountErr = &NoCloudSessionError{Cloud: "Nube", Command: "nube login"}
		r.preparer.WithLoginOffer(nil)

		_, err := r.prepare(context.Background())

		assert.ErrorContains(t, err, "nube login")
		assert.Empty(t, r.session.requests)
	})
}

func TestSessionPreparer_LoQueDetieneLaEjecucion(t *testing.T) {
	t.Run("el bootstrap no está aplicado en el destino de la sesión", func(t *testing.T) {
		r := newSessionRig(t)
		r.session.outputsErr = &BootstrapNotAppliedError{Environment: "sand", Detail: "en la cuenta 123"}

		_, err := r.prepare(context.Background())

		var missing *BootstrapNotAppliedError
		require.ErrorAs(t, err, &missing)
		assert.ErrorContains(t, err, "vex bootstrap sand")
	})
	t.Run("una variable reservada del contrato", func(t *testing.T) {
		r := newSessionRig(t, withEnv(t, "NUBE_LLAVE", "x"))

		_, err := r.prepare(context.Background())

		require.ErrorIs(t, err, ErrCloudConfig)
		assert.Empty(t, r.log, "no se toca la nube")
	})
	t.Run("la plantilla no coincide con el catálogo firmado", func(t *testing.T) {
		r := newSessionRig(t)
		r.preparer.WithTemplateCatalog(&fakeCatalog{listing: CatalogListing{Listed: true, BootstrapSHA256: "otra"}})

		_, err := r.prepare(context.Background())

		require.ErrorIs(t, err, ErrTemplateMismatch)
		assert.Empty(t, r.log)
	})
}

func TestSessionCredentials_SoloAbreLaEntregaEnLosPasosDeNube(t *testing.T) {
	r := newSessionRig(t)
	credentials := NewSessionCredentials(r.adapters, func(string) {})
	outputs := connectionOutputs()

	session, err := credentials.Open(context.Background(), CloudSessionRequest{
		Environment: "sand", CloudSteps: []string{"deploy"}, Connection: &CloudConnectionInfo{Status: ConnectionActive, Outputs: &outputs},
	})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"NUBE_PUERTA": "http://equipo/secreto", CloudContractEnv: "nube/v1"}, session.Env())
	assert.Empty(t, session.Mounts(), "nada se escribe en disco")
	aware := session.(StepAwareSession)
	require.NoError(t, aware.StepRunning(context.Background(), "test"))
	require.NoError(t, aware.StepRunning(context.Background(), "deploy"))
	require.NoError(t, aware.StepFinished("deploy"))
	require.NoError(t, session.Close())
	require.NoError(t, session.Close())
	require.NoError(t, aware.StepRunning(context.Background(), "deploy"))

	host := r.session.host
	assert.Equal(t, []bool{false, true, false, false}, host.allows, "cerrada fuera de deploy, al terminarlo y al cerrar; después, ni se toca")
	assert.Equal(t, 1, host.closes)
}

func TestSessionCredentials_SinDestinoNoHaySesion(t *testing.T) {
	r := newSessionRig(t)

	_, err := NewSessionCredentials(r.adapters, func(string) {}).Open(context.Background(), CloudSessionRequest{Environment: "sand"})

	assert.ErrorContains(t, err, "falta el destino")
	assert.Empty(t, r.session.opened)
}

// Sin sesión de vex, un `vex run` de punta a punta: ni portal ni token en disco; el contenedor recibe por dónde
// pedir la credencial y el motor, el destino.
func TestLocalExecutor_ConLaSesionDeLaNube(t *testing.T) {
	r := newSessionRig(t)
	h := newHarness(t, r.project)
	WithCloudPreparer(r.preparer)(h.executor)
	WithCloudCredentials(NewSessionCredentials(r.adapters, func(string) {}))(h.executor)

	require.NoError(t, h.executor.Run(context.Background(), "deploy", "sand"))

	assert.Equal(t, "http://equipo/secreto", h.engine.request.Secrets["NUBE_PUERTA"])
	assert.Equal(t, "nube/v1", h.engine.request.Secrets[CloudContractEnv])
	assert.NotEmpty(t, h.engine.request.Context)
	assert.Equal(t, 1, r.session.host.closes, "la entrega se cierra al terminar el intento")
	require.Len(t, h.presenter.clouds, 1)
	assert.Empty(t, h.presenter.clouds[0].ConnectionID)
}

func TestLazyCloud_EligeUnaSolaVezYSoloSiHaceFalta(t *testing.T) {
	r := newSessionRig(t)
	chosen := 0
	choose := func() (CloudPreparing, CloudCredentials, error) {
		chosen++
		return r.preparer, NewSessionCredentials(r.adapters, func(string) {}), nil
	}

	t.Run("un pipeline sin bootstrap no llega a elegir", func(t *testing.T) {
		preparer, credentials := NewLazyCloud(&fakeBootstraps{noBootstrap: true}, choose)
		h := newHarness(t, newProject(t))
		WithCloudPreparer(preparer)(h.executor)
		WithCloudCredentials(credentials)(h.executor)

		require.NoError(t, h.executor.Run(context.Background(), "test", "sand"))

		assert.Zero(t, chosen)
	})
	t.Run("con bootstrap elige una vez para preparar y para abrir la sesión", func(t *testing.T) {
		preparer, credentials := NewLazyCloud(r.bootstraps, choose)
		h := newHarness(t, r.project)
		WithCloudPreparer(preparer)(h.executor)
		WithCloudCredentials(credentials)(h.executor)

		require.NoError(t, h.executor.Run(context.Background(), "deploy", "sand"))

		assert.Equal(t, 1, chosen)
	})
	t.Run("si no se puede elegir, no se ejecuta nada", func(t *testing.T) {
		preparer, credentials := NewLazyCloud(r.bootstraps, func() (CloudPreparing, CloudCredentials, error) {
			return nil, nil, errors.New("llavero bloqueado")
		})
		h := newHarness(t, r.project)
		WithCloudPreparer(preparer)(h.executor)
		WithCloudCredentials(credentials)(h.executor)

		err := h.executor.Run(context.Background(), "deploy", "sand")

		assert.ErrorContains(t, err, "llavero bloqueado")
		assert.Zero(t, h.engine.attempts)
	})
}

// --- vex bootstrap sin sesión de vex ---

type sessionBootstrapRig struct {
	*sessionRig
	journal *fakeJournal
	service *SessionBootstrapService
}

func newSessionBootstrapRig(t *testing.T) *sessionBootstrapRig {
	t.Helper()
	r := &sessionBootstrapRig{sessionRig: newSessionRig(t), journal: &fakeJournal{}}
	// Recién llegado: en la nube aún no hay nada aplicado.
	r.session.outputsErr = &BootstrapNotAppliedError{Environment: "sand"}
	base := t.TempDir()
	workspace := NewWorkspace(&stubProjectRepo{loaded: r.project, existsBool: true}, &fakeSources{}, &fakeImages{}, r.notify,
		LocalExecutorConfig{WorkDir: "/work", StoreDir: filepath.Join(base, "store"), SpaceDir: filepath.Join(base, "space"), MaterialDir: filepath.Join(base, "material")})
	r.service = NewSessionBootstrapService(workspace, r.bootstraps, r.adapters, signedCatalog(), r.journal, r.notify)
	r.service.now = func() time.Time { return fixedNow() }
	return r
}

func TestSessionBootstrap_AplicaSoloConLaSesionDeLaNube(t *testing.T) {
	r := newSessionBootstrapRig(t)

	plan, err := r.service.Plan(context.Background(), BootstrapOptions{Environment: "sand", Region: "sur"})
	require.NoError(t, err)

	assert.True(t, plan.SessionOnly)
	assert.Equal(t, BootstrapConnect, plan.Mode)
	assert.True(t, plan.NeedsAcceptance())
	assert.Equal(t, "sur", plan.Region)
	assert.Equal(t, []string{"validate", "account", "register:Nube.Red", "preview"}, r.log)

	result, err := r.service.Apply(context.Background(), plan, Acceptance{Confirmed: true})

	require.NoError(t, err)
	assert.True(t, result.SessionOnly)
	assert.Empty(t, result.ConnectionID)
	assert.Equal(t, "apply:sello-1", r.log[len(r.log)-1], "se aplica lo previsualizado y nada más: ni confianza ni portal")
	require.Len(t, r.provider.requests, 2)
	assert.Equal(t, r.operationName(), r.provider.requests[1].Name, "con el nombre que después busca `vex run`")
	require.Len(t, r.journal.records, 2)
	assert.Equal(t, "accepted", r.journal.records[0].Outcome)
	assert.Equal(t, "applied", r.journal.records[1].Outcome)
	assert.Empty(t, r.journal.records[1].ConnectionID)
}

func TestSessionBootstrap_SiYaEstaAplicadoYNoCambiaNadaNoPideAceptar(t *testing.T) {
	r := newSessionBootstrapRig(t)
	r.session.outputsErr = nil
	r.provider.preview = BootstrapPreview{Seal: "sello-1", Changes: []PlannedChange{{Action: ChangeNone, Kind: "grupo", Name: "rg"}}}

	plan, err := r.service.Plan(context.Background(), BootstrapOptions{Environment: "sand"})
	require.NoError(t, err)

	assert.Equal(t, BootstrapUpToDate, plan.Mode)
	assert.Equal(t, "sur", plan.Region, "la región es la de lo ya aplicado")
	_, err = r.service.Apply(context.Background(), plan, Acceptance{})
	require.NoError(t, err)
	assert.NotContains(t, r.log, "apply:sello-1")
	assert.Empty(t, r.journal.records)
}

func TestSessionBootstrap_LoQueNoSeAplica(t *testing.T) {
	t.Run("sin aceptar", func(t *testing.T) {
		r := newSessionBootstrapRig(t)
		plan, err := r.service.Plan(context.Background(), BootstrapOptions{Environment: "sand", Region: "sur"})
		require.NoError(t, err)

		_, err = r.service.Apply(context.Background(), plan, Acceptance{})

		require.ErrorIs(t, err, ErrBootstrapNotAccepted)
		assert.NotContains(t, r.log, "apply:sello-1")
	})
	t.Run("el bootstrap cambió después de la vista previa", func(t *testing.T) {
		r := newSessionBootstrapRig(t)
		plan, err := r.service.Plan(context.Background(), BootstrapOptions{Environment: "sand", Region: "sur"})
		require.NoError(t, err)
		r.bootstraps.bootstrap.Fingerprint = "otra"

		_, err = r.service.Apply(context.Background(), plan, Acceptance{Confirmed: true})

		require.ErrorIs(t, err, ErrBootstrapChanged)
		assert.NotContains(t, r.log, "apply:sello-1")
	})
	t.Run("--reconnect no aplica sin sesión de vex", func(t *testing.T) {
		r := newSessionBootstrapRig(t)

		_, err := r.service.Plan(context.Background(), BootstrapOptions{Environment: "sand", Reconnect: true})

		require.ErrorIs(t, err, ErrReconnectNeedsVexSession)
		assert.Empty(t, r.log)
	})
	t.Run("la primera vez hace falta la región", func(t *testing.T) {
		r := newSessionBootstrapRig(t)

		_, err := r.service.Plan(context.Background(), BootstrapOptions{Environment: "sand"})

		assert.ErrorContains(t, err, "indica la región")
	})
}

func TestSessionBootstrap_Check(t *testing.T) {
	t.Run("sin aplicar", func(t *testing.T) {
		r := newSessionBootstrapRig(t)

		report, err := r.service.Check(context.Background(), "sand")

		require.NoError(t, err)
		assert.True(t, report.SessionOnly)
		assert.True(t, report.Failed())
		assert.NotContains(t, r.log, "preview")
	})
	t.Run("aplicado y sin cambios", func(t *testing.T) {
		r := newSessionBootstrapRig(t)
		r.session.outputsErr = nil
		r.provider.preview = BootstrapPreview{}

		report, err := r.service.Check(context.Background(), "sand")

		require.NoError(t, err)
		assert.False(t, report.Failed())
		assert.Len(t, report.Items, 2)
	})
	t.Run("la nube ya no es lo que deja el bootstrap", func(t *testing.T) {
		r := newSessionBootstrapRig(t)
		r.session.outputsErr = nil

		report, err := r.service.Check(context.Background(), "sand")

		require.NoError(t, err)
		assert.True(t, report.Failed())
	})
}
