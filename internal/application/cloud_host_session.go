package application

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jairoprogramador/vex/internal/domain/project/aggregates"
	proVos "github.com/jairoprogramador/vex/internal/domain/project/vos"
)

// SessionProvider pone al alcance de los pasos de nube la sesión que la persona tiene abierta en este equipo. Es
// el camino de quien ejecuta sin sesión de vex: quien autentica y quien da los permisos es la nube.
type SessionProvider interface {
	// Outputs lee de la nube lo que dejó el bootstrap req.Name, con la sesión req.Account. Si ahí no está
	// aplicado devuelve *BootstrapNotAppliedError.
	Outputs(ctx context.Context, req BootstrapRequest) (ConnectionOutputs, error)
	// Open prepara la entrega de la credencial temporal de esa sesión al contenedor. Lo que sirve para renovarla
	// nunca sale del equipo. warn recibe los avisos para la persona; nunca llevan la credencial.
	Open(ctx context.Context, outputs ConnectionOutputs, warn func(string)) (HostSession, error)
}

// HostSession es la sesión de la persona vista desde el contenedor de un intento.
type HostSession interface {
	// Env son las variables con las que el contenedor encuentra la credencial y el destino.
	Env() map[string]string
	// Allow abre o cierra la entrega: solo está abierta mientras corre un paso de nube.
	Allow(open bool)
	Close() error
}

// BootstrapNotAppliedError: en el destino de la sesión de la nube no está aplicado el bootstrap del ambiente.
type BootstrapNotAppliedError struct {
	Environment string
	// Detail dice dónde se buscó, con las palabras de la nube; ya sin caracteres de control.
	Detail string
}

func (e *BootstrapNotAppliedError) Error() string {
	text := fmt.Sprintf("El bootstrap de '%s' no está aplicado", e.Environment)
	if e.Detail != "" {
		text += " " + e.Detail
	}
	return text + fmt.Sprintf(".\n→ Si aún no se aplicó: vex bootstrap %s (lo hace quien tenga permisos para crear la "+
		"infraestructura).\n→ Si ya se aplicó, tu sesión de la nube apunta a otro destino: cámbialo y repite", e.Environment)
}

// sessionRequest es el bootstrap de un ambiente tal como lo nombra quien trabaja solo con la sesión de la nube:
// los mismos nombres que usa `vex bootstrap`, calculados aquí porque no hay portal que los dé.
func sessionRequest(
	project *aggregates.Project, account CloudAccount, bootstrap PipelineBootstrap, adapter CloudAdapter, environment, region string,
) BootstrapRequest {
	id := project.ID().String()
	slug := ProjectSlug(project.Data().Name(), id)
	return BootstrapRequest{
		Account: account, Bootstrap: bootstrap,
		Name:      BootstrapOperationName(slug, environment, adapter.Bootstrap().OperationNameLimit()),
		ProjectID: id, ProjectSlug: slug, Environment: environment, Region: region,
	}
}

// SessionPreparer prepara un intento que corre con la sesión de la nube de la persona. No habla con vex: lee el
// bootstrap del pipeline, comprueba la sesión (y ofrece abrirla) y lee de la nube lo que dejó el bootstrap.
type SessionPreparer struct {
	bootstraps BootstrapReader
	adapters   CloudAdapters
	notify     Notifier
	// catalog es el catálogo firmado contra el que se comparan las plantillas; nil si no se inyectó.
	catalog TemplateCatalog
	// offerLogin decide si se abre el inicio de sesión de la nube cuando falta; nil = nunca.
	offerLogin func(command string) (bool, error)
}

func NewSessionPreparer(bootstraps BootstrapReader, adapters CloudAdapters, notify Notifier) *SessionPreparer {
	return &SessionPreparer{bootstraps: bootstraps, adapters: adapters, notify: notify}
}

// WithTemplateCatalog hace que cada plantilla se compare con el catálogo firmado antes de usar su bootstrap.
func (p *SessionPreparer) WithTemplateCatalog(catalog TemplateCatalog) *SessionPreparer {
	p.catalog = catalog
	return p
}

// WithLoginOffer indica quién decide abrir el inicio de sesión de la nube cuando no hay sesión.
func (p *SessionPreparer) WithLoginOffer(offer func(command string) (bool, error)) *SessionPreparer {
	p.offerLogin = offer
	return p
}

func (p *SessionPreparer) reader() BootstrapReader { return p.bootstraps }

func (p *SessionPreparer) begin(_ context.Context, project *aggregates.Project, _ *PhaseTimer) (cloudPreparation, error) {
	return &sessionPreparation{preparer: p, project: project}, nil
}

type sessionPreparation struct {
	preparer *SessionPreparer
	project  *aggregates.Project
}

func (*sessionPreparation) Close() {}

// Ready comprueba, con el pipeline ya clonado, que el intento puede correr con la sesión de la nube: que haya
// sesión y que en su destino esté aplicado el bootstrap del ambiente.
func (p *sessionPreparation) Ready(ctx context.Context, pipeline Source, environment string) (CloudPlan, error) {
	c := p.preparer
	bootstrap, err := c.bootstraps.Read(pipeline.Path)
	if err != nil {
		return CloudPlan{}, err
	}
	origin, err := CheckTemplateOrigin(c.catalog, p.project.Pipeline().URL(), pipeline.Commit, bootstrap)
	if err != nil {
		return CloudPlan{}, err
	}
	adapter, err := c.adapters.Lookup(bootstrap.Manifest.Contract)
	if err != nil {
		return CloudPlan{}, err
	}
	reserved := slices.Concat(proVos.NeutralReservedEnvPrefixes, adapter.Workload().ReservedEnvPrefixes())
	if err := ValidateCloudConfig(p.project, reserved); err != nil {
		return CloudPlan{}, err
	}
	account, err := cloudAccount(ctx, adapter.Bootstrap(), c.offerLogin)
	if err != nil {
		return CloudPlan{}, err
	}
	outputs, err := adapter.Session().Outputs(ctx, sessionRequest(p.project, account, bootstrap, adapter, environment, ""))
	if err != nil {
		return CloudPlan{}, err
	}

	if ref := p.project.Pipeline().Ref(); !commitSHAPattern.MatchString(ref) {
		c.notify.Warn(fmt.Sprintf(
			"El pipeline apunta a %q, que puede cambiar sin que lo notes. Fija un commit con \"ref: <sha>\" en vexconfig.yaml.", ref))
	}
	if origin == TemplateUnsigned {
		c.notify.Warn(UnsignedTemplateNotice)
	}
	return CloudPlan{
		Connection: CloudConnectionInfo{Status: ConnectionActive, Outputs: &outputs},
		Bootstrap:  bootstrap, Adapter: adapter,
	}, nil
}

// SessionCredentials entrega a los pasos de nube la credencial temporal de la sesión que la persona tiene abierta
// en este equipo. Lo propio de cada nube lo aporta el adaptador del contrato.
type SessionCredentials struct {
	adapters CloudAdapters
	warn     func(string)
}

var _ CloudCredentials = (*SessionCredentials)(nil)

func NewSessionCredentials(adapters CloudAdapters, warn func(string)) *SessionCredentials {
	return &SessionCredentials{adapters: adapters, warn: warn}
}

// Open prepara la entrega para un intento. Hasta que corre un paso de nube no se entrega nada.
func (c *SessionCredentials) Open(ctx context.Context, req CloudSessionRequest) (CloudSession, error) {
	if req.Connection == nil || req.Connection.Outputs == nil {
		return nil, errors.New("falta el destino de la nube: la ejecución no se preparó con la sesión de la nube")
	}
	outputs := *req.Connection.Outputs
	adapter, err := c.adapters.Lookup(outputs.ContractID)
	if err != nil {
		return nil, err
	}
	host, err := adapter.Session().Open(ctx, outputs, c.warn)
	if err != nil {
		return nil, err
	}
	env := maps.Clone(host.Env())
	env[CloudContractEnv] = string(outputs.ContractID)
	cloudSteps := make(map[string]bool, len(req.CloudSteps))
	for _, step := range req.CloudSteps {
		cloudSteps[step] = true
	}
	return &hostStepSession{host: host, env: env, cloudSteps: cloudSteps}, nil
}

// hostStepSession abre la entrega solo mientras corre un paso de nube. Como la sesión del portal, no cuenta
// eventos: cualquier noticia de un paso dice en cuál está el motor.
type hostStepSession struct {
	host       HostSession
	env        map[string]string
	cloudSteps map[string]bool

	// mu protege closed: los eventos del motor y el cierre llegan de goroutines distintas.
	mu     sync.Mutex
	closed bool
}

var (
	_ CloudSession     = (*hostStepSession)(nil)
	_ StepAwareSession = (*hostStepSession)(nil)
)

func (s *hostStepSession) Env() map[string]string { return maps.Clone(s.env) }

// Mounts: nada se escribe en disco; la credencial se pide a este equipo cada vez.
func (*hostStepSession) Mounts() []Mount { return nil }

func (s *hostStepSession) StepRunning(_ context.Context, step string) error {
	s.allow(s.cloudSteps[step])
	return nil
}

func (s *hostStepSession) StepFinished(string) error {
	s.allow(false)
	return nil
}

func (s *hostStepSession) allow(open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.host.Allow(open)
	}
}

// Close cierra la entrega, con o sin paso en curso. Es idempotente.
func (s *hostStepSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.host.Allow(false)
	return s.host.Close()
}

// lazyCloud aplaza hasta el primer uso la elección de quién da las credenciales de nube: mirar si hay sesión de
// vex lee el llavero, y un pipeline sin bootstrap de nube no debe llegar a tocarlo.
type lazyCloud struct {
	bootstraps BootstrapReader
	choose     func() (CloudPreparing, CloudCredentials, error)

	once        sync.Once
	preparer    CloudPreparing
	credentials CloudCredentials
	err         error
}

// NewLazyCloud devuelve un preparador y una fuente de credenciales que se eligen juntos, una sola vez, la primera
// vez que hacen falta. bootstraps es el lector del bootstrap del pipeline, que no depende de la elección.
func NewLazyCloud(bootstraps BootstrapReader, choose func() (CloudPreparing, CloudCredentials, error)) (CloudPreparing, CloudCredentials) {
	lazy := &lazyCloud{bootstraps: bootstraps, choose: choose}
	return lazy, lazy
}

func (l *lazyCloud) resolve() error {
	l.once.Do(func() { l.preparer, l.credentials, l.err = l.choose() })
	return l.err
}

func (l *lazyCloud) reader() BootstrapReader { return l.bootstraps }

func (l *lazyCloud) begin(ctx context.Context, project *aggregates.Project, timer *PhaseTimer) (cloudPreparation, error) {
	if err := l.resolve(); err != nil {
		return nil, err
	}
	return l.preparer.begin(ctx, project, timer)
}

func (l *lazyCloud) Open(ctx context.Context, req CloudSessionRequest) (CloudSession, error) {
	if err := l.resolve(); err != nil {
		return nil, err
	}
	return l.credentials.Open(ctx, req)
}
