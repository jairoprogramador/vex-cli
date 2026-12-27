package azure

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jairoprogramador/vex/internal/application"
)

// loopback abre el servicio de tokens en el propio equipo de pruebas: no hace falta Docker.
func loopback() (net.Listener, string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	return listener, "127.0.0.1", err
}

func hostToken(expiresIn time.Duration) string {
	return fmt.Sprintf(`{"accessToken":"token-de-la-persona","expires_on":%d,"tokenType":"Bearer"}`, time.Now().Add(expiresIn).Unix())
}

// openSession abre la sesión del equipo sobre az y devuelve sus avisos.
func openSession(t *testing.T, az *fakeAz) (application.HostSession, *[]string) {
	t.Helper()
	var warnings []string
	provider := sessionProvider{az: az, listen: loopback}
	session, err := provider.Open(context.Background(), fullOutputs(t), func(text string) { warnings = append(warnings, text) })
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return session, &warnings
}

func get(t *testing.T, url string) (int, map[string]string) {
	t.Helper()
	resp, err := http.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	body := map[string]string{}
	require.NoError(t, json.Unmarshal(raw, &body), string(raw))
	return resp.StatusCode, body
}

func TestSession_LasVariablesSonLasDeLaPersonaNoLasDeLaIdentidadDeDespliegue(t *testing.T) {
	session, _ := openSession(t, &fakeAz{})
	env := session.Env()
	p := fullOutputs(t).Params

	assert.Equal(t, "host", env["VEX_AZURE_SESSION"])
	assert.Equal(t, p["tenant_id"], env["ARM_TENANT_ID"])
	assert.Equal(t, p["subscription_id"], env["AZURE_SUBSCRIPTION_ID"])
	assert.Equal(t, p["resource_group"], env["VEX_AZURE_RESOURCE_GROUP"])
	assert.Equal(t, application.ContainerStepTmpDir+"/azure", env["AZURE_CONFIG_DIR"], "la sesión de az sigue siendo de un solo paso")
	for _, name := range []string{"AZURE_CLIENT_ID", "ARM_CLIENT_ID", "AZURE_FEDERATED_TOKEN_FILE", "ARM_OIDC_TOKEN_FILE_PATH", "ARM_USE_OIDC"} {
		assert.NotContains(t, env, name)
	}
	require.NotEmpty(t, env["IDENTITY_HEADER"])
	assert.True(t, strings.HasPrefix(env["IDENTITY_ENDPOINT"], "http://127.0.0.1:"))
	assert.True(t, strings.HasSuffix(env["IDENTITY_ENDPOINT"], "/"+env["IDENTITY_HEADER"]+"/token"))
}

func TestSession_SoloEntregaElTokenDuranteUnPasoDeNube(t *testing.T) {
	az := &fakeAz{replies: map[string]reply{"account get-access-token": {out: hostToken(time.Hour)}}}
	session, _ := openSession(t, az)
	url := session.Env()["IDENTITY_ENDPOINT"] + "?api-version=2019-08-01&resource=https://management.azure.com/"

	status, body := get(t, url)
	assert.Equal(t, http.StatusForbidden, status, "nace cerrada")
	assert.Equal(t, "outside_cloud_step", body["error"])
	assert.Empty(t, az.calls, "fuera de un paso de nube no se pide nada a az")

	session.Allow(true)
	status, body = get(t, url)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "token-de-la-persona", body["access_token"])
	assert.Equal(t, "Bearer", body["token_type"])
	assert.Equal(t, "https://management.azure.com", body["resource"])
	assert.NotEmpty(t, body["expires_on"])
	assert.NotEmpty(t, body["expires_in"])
	assert.Equal(t, [][]string{{
		"account", "get-access-token", "--resource", "https://management.azure.com",
		"--subscription", fullOutputs(t).Params["subscription_id"], "--output", "json",
	}}, az.calls, "el token se pide a la sesión de la persona, para la suscripción del bootstrap")

	session.Allow(false)
	status, _ = get(t, url)
	assert.Equal(t, http.StatusForbidden, status, "al terminar el paso se cierra")
}

func TestSession_LoQueNoEntrega(t *testing.T) {
	az := &fakeAz{replies: map[string]reply{"account get-access-token": {out: hostToken(time.Hour)}}}
	session, warnings := openSession(t, az)
	session.Allow(true)
	endpoint := session.Env()["IDENTITY_ENDPOINT"]
	secret := session.Env()["IDENTITY_HEADER"]

	t.Run("sin el secreto en la ruta", func(t *testing.T) {
		status, body := get(t, strings.Replace(endpoint, secret, "otro", 1)+"?resource=https://management.azure.com/")
		assert.Equal(t, http.StatusForbidden, status)
		assert.Equal(t, "forbidden", body["error"])
	})
	t.Run("un servicio que no está permitido", func(t *testing.T) {
		for range 2 {
			status, body := get(t, endpoint+"?resource=https://ejemplo.invalid")
			assert.Equal(t, http.StatusBadRequest, status)
			assert.Equal(t, "invalid_resource", body["error"])
		}
		require.Len(t, *warnings, 1, "se avisa una vez, no en cada reintento")
		assert.Contains(t, (*warnings)[0], "https://ejemplo.invalid")
	})
	assert.Empty(t, az.calls, "nada de lo rechazado llega a az")
}

func TestSession_SiLaSesionDelEquipoNoDaTokenSeAvisaSinFiltrarNada(t *testing.T) {
	az := &fakeAz{replies: map[string]reply{"account get-access-token": {err: &CommandError{Command: "account get-access-token", Stderr: "AADSTS700082: expired"}}}}
	session, warnings := openSession(t, az)
	session.Allow(true)

	status, body := get(t, session.Env()["IDENTITY_ENDPOINT"]+"?resource=https://storage.azure.com")

	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Equal(t, "host_session", body["error"])
	require.Len(t, *warnings, 1)
	assert.Contains(t, (*warnings)[0], "az login")
}

func TestSession_UnAzAntiguoSinVencimientoSeRechaza(t *testing.T) {
	az := &fakeAz{replies: map[string]reply{"account get-access-token": {out: `{"accessToken":"x","expiresOn":"2026-12-12 10:00:00.000000"}`}}}
	session, warnings := openSession(t, az)
	session.Allow(true)

	status, _ := get(t, session.Env()["IDENTITY_ENDPOINT"]+"?resource=https://management.azure.com")

	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Contains(t, (*warnings)[0], "2.54")
}

func TestSessionOutputs_LeeLoQueDejoElBootstrap(t *testing.T) {
	doc := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(deploymentResult(validDeploymentOutputs())), &doc))
	doc["location"] = "eastus2"
	az := &fakeAz{replies: map[string]reply{"deployment sub show": {out: string(mustEncode(doc))}}}
	req := bootstrapRequest(t)
	req.Region = "" // quien lee un bootstrap ya aplicado no sabe la región

	outputs, err := NewWithRunner(az).Session().Outputs(context.Background(), req)

	require.NoError(t, err)
	assert.Equal(t, "eastus2", outputs.Params["location"], "la región es la del despliegue")
	assert.Equal(t, testSubscription, outputs.Params["subscription_id"])
	assert.Equal(t, [][]string{{
		"deployment", "sub", "show", "--name", testOperation, "--subscription", testSubscription, "--output", "json",
	}}, az.calls)
}

func TestSessionOutputs_Errores(t *testing.T) {
	failure := func(stderr string) *fakeAz {
		return &fakeAz{replies: map[string]reply{"deployment sub show": {err: &CommandError{Command: "deployment sub show", Stderr: stderr}}}}
	}

	t.Run("el bootstrap no está aplicado en esa suscripción", func(t *testing.T) {
		_, err := NewWithRunner(failure("(DeploymentNotFound) Deployment 'x' could not be found.")).Session().Outputs(context.Background(), bootstrapRequest(t))

		var missing *application.BootstrapNotAppliedError
		require.ErrorAs(t, err, &missing)
		assert.Equal(t, "sand", missing.Environment)
		assert.ErrorContains(t, err, "vex bootstrap sand")
		assert.ErrorContains(t, err, testSubscription)
	})
	t.Run("la persona no puede leer el despliegue", func(t *testing.T) {
		_, err := NewWithRunner(failure("(AuthorizationFailed) The client does not have authorization")).Session().Outputs(context.Background(), bootstrapRequest(t))

		assert.ErrorContains(t, err, "Reader")
	})
	t.Run("otro fallo de az sale tal cual", func(t *testing.T) {
		_, err := NewWithRunner(failure("sin red")).Session().Outputs(context.Background(), bootstrapRequest(t))

		var failed *CommandError
		assert.ErrorAs(t, err, &failed)
	})
}
