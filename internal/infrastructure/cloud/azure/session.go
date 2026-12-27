package azure

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jairoprogramador/vex/internal/application"
)

// sessionProvider entrega a los pasos de nube la sesión de `az` de la persona. Ni `az` ni Terraform aceptan un
// token de acceso suelto, y copiar ~/.azure entregaría el token de refresco; por eso el contenedor ve esta sesión
// como una identidad administrada: pide cada token a un servicio que vive en este equipo mientras dura el
// intento, y el servicio se lo pide al `az` de la persona.
type sessionProvider struct {
	az Runner
	// listen abre el puerto del servicio de tokens y dice con qué nombre lo alcanza el contenedor.
	listen func() (net.Listener, string, error)
}

var _ application.SessionProvider = sessionProvider{}

// Outputs lee las salidas del despliegue del bootstrap en la suscripción de la sesión.
func (p sessionProvider) Outputs(ctx context.Context, req application.BootstrapRequest) (application.ConnectionOutputs, error) {
	none := application.ConnectionOutputs{}
	subscription, err := subscriptionOf(req.Account)
	if err != nil {
		return none, err
	}
	if !deploymentPattern.MatchString(req.Name) {
		return none, errors.New("el nombre del despliegue del bootstrap no tiene el formato esperado")
	}
	raw, err := p.az.Run(ctx, "deployment", "sub", "show", "--name", req.Name, "--subscription", subscription, "--output", "json")
	var failed *CommandError
	switch {
	case errors.As(err, &failed) && strings.Contains(failed.Stderr, "DeploymentNotFound"):
		return none, &application.BootstrapNotAppliedError{
			Environment: req.Environment,
			Detail:      fmt.Sprintf("en la suscripción %s (no existe el despliegue %s)", subscription, req.Name),
		}
	case errors.As(err, &failed) && strings.Contains(failed.Stderr, "AuthorizationFailed"):
		return none, fmt.Errorf("tu cuenta de Azure no puede leer el despliegue %s de la suscripción %s: pide a quien "+
			"administra la suscripción el rol Reader sobre ella (o permiso de lectura de sus despliegues)", req.Name, subscription)
	case err != nil:
		return none, err
	}
	return readOutputs(raw, req)
}

// Open levanta el servicio de tokens del intento. Nace cerrado: solo responde mientras corre un paso de nube.
func (p sessionProvider) Open(_ context.Context, outputs application.ConnectionOutputs, warn func(string)) (application.HostSession, error) {
	env, dropped, err := contractEnv(outputs)
	if err != nil {
		return nil, fmt.Errorf("lo que dejó el bootstrap no cumple el contrato %s: %w", ContractV1, err)
	}
	if len(dropped) > 0 {
		warn("El bootstrap trae datos que esta versión de vex no conoce y no se entregan al pipeline: " + strings.Join(dropped, ", "))
	}
	// El paso corre como la persona, no como la identidad de despliegue: su id no debe guiar a `az` ni a Terraform.
	delete(env, "AZURE_CLIENT_ID")
	delete(env, "ARM_CLIENT_ID")

	secret, err := newSecret()
	if err != nil {
		return nil, err
	}
	listener, host, err := p.listen()
	if err != nil {
		return nil, err
	}
	broker := &tokenBroker{az: p.az, subscription: outputs.Params["subscription_id"], secret: secret, warn: warn}
	broker.server = &http.Server{Handler: broker, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = broker.server.Serve(listener) }()

	port := listener.Addr().(*net.TCPAddr).Port
	// `az login --identity` y sus renovaciones leen estas dos variables (forma App Service de la identidad
	// administrada). El secreto va también en la ruta: Terraform, si se le apunta aquí, no envía la cabecera.
	env["IDENTITY_ENDPOINT"] = "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/" + secret + "/token"
	env["IDENTITY_HEADER"] = secret
	env[sessionModeEnv] = sessionModeHost
	broker.env = env
	return broker, nil
}

const (
	// sessionModeEnv le dice a vex-azure-login que la sesión es la de la persona, servida por este equipo.
	sessionModeEnv  = "VEX_AZURE_SESSION"
	sessionModeHost = "host"
)

// allowedAudiences son los servicios para los que se entrega un token: los que usan `az` y Terraform al desplegar.
// Cualquier otro se rechaza y se avisa, para que añadirlo sea una decisión.
var allowedAudiences = map[string]bool{
	"https://management.azure.com":        true,
	"https://management.core.windows.net": true,
	"https://storage.azure.com":           true,
	"https://vault.azure.net":             true,
	"https://graph.microsoft.com":         true,
	"https://containerregistry.azure.net": true,
}

// tokenBroker es el servicio de tokens de un intento. Por cada petición ejecuta `az account get-access-token` con
// la sesión de la persona y devuelve solo el token de acceso: el de refresco nunca sale de este equipo.
type tokenBroker struct {
	az           Runner
	subscription string
	secret       string
	env          map[string]string
	server       *http.Server
	warn         func(string)

	mu   sync.Mutex
	open bool
	// warned evita repetir el mismo aviso en cada reintento del contenedor.
	warned map[string]bool
}

var _ application.HostSession = (*tokenBroker)(nil)

func (b *tokenBroker) Env() map[string]string { return b.env }

func (b *tokenBroker) Allow(open bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open = open
}

func (b *tokenBroker) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := b.server.Shutdown(ctx); err != nil {
		return b.server.Close()
	}
	return nil
}

func (b *tokenBroker) allowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open
}

func (b *tokenBroker) warnOnce(key, text string) {
	b.mu.Lock()
	first := !b.warned[key]
	if first {
		if b.warned == nil {
			b.warned = map[string]bool{}
		}
		b.warned[key] = true
	}
	b.mu.Unlock()
	if first {
		b.warn(text)
	}
}

func (b *tokenBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	prefix := "/" + b.secret + "/"
	if r.Method != http.MethodGet || len(r.URL.Path) < len(prefix) ||
		subtle.ConstantTimeCompare([]byte(r.URL.Path[:len(prefix)]), []byte(prefix)) != 1 {
		respond(w, http.StatusForbidden, tokenError{Code: "forbidden"})
		return
	}
	if !b.allowed() {
		respond(w, http.StatusForbidden, tokenError{Code: "outside_cloud_step",
			Description: "vex solo entrega la credencial de Azure durante los pasos de cloud_steps del bootstrap"})
		return
	}
	resource := r.URL.Query().Get("resource")
	audience := strings.TrimRight(strings.TrimSuffix(resource, "/.default"), "/")
	if !allowedAudiences[audience] {
		b.warnOnce("aud:"+audience, fmt.Sprintf(
			"Un paso pidió un token de Azure para %q y vex no lo entrega: no está entre los servicios permitidos.", clean(audience, 120)))
		respond(w, http.StatusBadRequest, tokenError{Code: "invalid_resource", Description: "vex no entrega tokens para ese servicio"})
		return
	}
	token, err := b.hostToken(r.Context(), audience)
	if err != nil {
		b.warnOnce("az", "No se pudo obtener un token de Azure con la sesión de este equipo: "+err.Error()+
			". Si la sesión venció, ejecuta `az login` y vuelve a intentarlo.")
		respond(w, http.StatusUnauthorized, tokenError{Code: "host_session",
			Description: "la sesión de Azure del equipo no dio un token: repite `az login` fuera del contenedor"})
		return
	}
	respond(w, http.StatusOK, token)
}

// tokenResponse lleva los campos que leen las dos formas del punto de identidad administrada (App Service:
// expires_on; IMDS: expires_in). Los números van como texto, igual que los devuelve Azure.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Resource    string `json:"resource"`
	ExpiresOn   string `json:"expires_on"`
	ExpiresIn   string `json:"expires_in"`
}

type tokenError struct {
	Code        string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

// hostToken pide el token al `az` de la persona. El error nunca lleva el token.
func (b *tokenBroker) hostToken(ctx context.Context, audience string) (tokenResponse, error) {
	raw, err := b.az.Run(ctx, "account", "get-access-token", "--resource", audience, "--subscription", b.subscription, "--output", "json")
	if err != nil {
		return tokenResponse{}, err
	}
	var got struct {
		AccessToken string      `json:"accessToken"`
		ExpiresOn   json.Number `json:"expires_on"`
	}
	if err := json.Unmarshal(raw, &got); err != nil || got.AccessToken == "" {
		return tokenResponse{}, errors.New("`az account get-access-token` devolvió algo que no se entiende")
	}
	expiresOn, err := got.ExpiresOn.Int64()
	if err != nil {
		return tokenResponse{}, errors.New("`az account get-access-token` no dijo cuándo vence el token: actualiza la CLI de Azure (2.54 o posterior)")
	}
	return tokenResponse{
		AccessToken: got.AccessToken, TokenType: "Bearer", Resource: audience,
		ExpiresOn: strconv.FormatInt(expiresOn, 10),
		ExpiresIn: strconv.FormatInt(max(expiresOn-time.Now().Unix(), 0), 10),
	}, nil
}

func respond(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func newSecret() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generar el secreto del servicio de tokens: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// listenForContainers abre el puerto por el que el contenedor del intento alcanza este equipo, sin exponerlo a la
// red. Con Docker Desktop (macOS, Windows) el contenedor llega al loopback del equipo por host.docker.internal.
// En Linux llega por la pasarela del puente de Docker: se escucha solo en esa dirección.
func listenForContainers() (net.Listener, string, error) {
	host, advertised := "127.0.0.1", "host.docker.internal"
	if runtime.GOOS == "linux" {
		gateway, err := dockerBridgeAddress()
		if err != nil {
			return nil, "", err
		}
		host, advertised = gateway, gateway
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(host, "0"))
	if err != nil {
		return nil, "", fmt.Errorf("abrir el servicio de tokens en %s: %w", host, err)
	}
	return listener, advertised, nil
}

// dockerBridgeAddress es la dirección IPv4 de este equipo en el puente por defecto de Docker (docker0).
func dockerBridgeAddress() (string, error) {
	unavailable := errors.New("no encuentro el puente de Docker (docker0) para entregar la sesión de Azure al contenedor: " +
		"con Docker sin privilegios o con otra red, esta versión de vex aún no sabe hacerlo")
	bridge, err := net.InterfaceByName("docker0")
	if err != nil {
		return "", unavailable
	}
	addresses, err := bridge.Addrs()
	if err != nil {
		return "", unavailable
	}
	for _, address := range addresses {
		if ip, ok := address.(*net.IPNet); ok && ip.IP.To4() != nil {
			return ip.IP.String(), nil
		}
	}
	return "", unavailable
}
