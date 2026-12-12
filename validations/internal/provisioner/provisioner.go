package provisioner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/migrationcore/migrationcore/shared/config"
	"github.com/migrationcore/migrationcore/shared/ipc"
)

// ProvisionOptions configures ephemeral legacy and target twin provisioning.
type ProvisionOptions struct {
	BaseDir   string
	TargetDir string
	RunID     string
	Config    *config.Config
	Emitter   *ipc.Emitter
}

// TwinEnvironment holds active dynamic endpoints and handles deterministic teardown.
type TwinEnvironment struct {
	RunID                 string
	LegacyURL             string
	TargetURL             string
	LegacyPostgresDSN     string
	TargetPostgresDSN     string
	LegacyLocalStackURL   string
	LocalStackURL         string
	TFLocalApplied        bool
	TFLocalResourcesCount int

	mu         sync.Mutex
	containers []testcontainers.Container
	networks   []*testcontainers.DockerNetwork
	legacyApp  testcontainers.Container
	targetApp  testcontainers.Container
	cleaned    bool
}

// Provision creates two isolated internal Docker networks, starts PostgreSQL twins,
// LocalStack + tflocal (when enabled), extra containers, and both application containers
// with dynamic loopback ports and cgroup security limits.
func Provision(ctx context.Context, opts ProvisionOptions) (*TwinEnvironment, error) {
	if opts.Config == nil {
		return nil, &InfraError{Stage: "provision_init", Message: "config is nil"}
	}
	cfg := opts.Config
	ensureRyukSELinuxConfig()
	env := &TwinEnvironment{RunID: opts.RunID}

	success := false
	defer func() {
		if !success {
			_ = env.Teardown(context.Background())
		}
	}()

	emitStage(opts.Emitter, "twin_networks", "Creating isolated Docker bridge networks for legacy and target twins", 20)

	legacyNet, err := network.New(ctx,
		network.WithLabels(twinLabels(opts.RunID, "legacy")),
	)
	if err != nil {
		return nil, &InfraError{Stage: "network_legacy", Message: "create isolated legacy network", Cause: err}
	}
	env.networks = append(env.networks, legacyNet)

	targetNet, err := network.New(ctx,
		network.WithLabels(twinLabels(opts.RunID, "target")),
	)
	if err != nil {
		return nil, &InfraError{Stage: "network_target", Message: "create isolated target network", Cause: err}
	}
	env.networks = append(env.networks, targetNet)

	limits := cfg.Infrastructure.ContainerLimits

	// 1 & 2. Legacy and Target PostgreSQL (+ migrations, seeds, and legacy extra containers) in parallel
	emitStage(opts.Emitter, "twin_postgres", "Starting isolated PostgreSQL containers for legacy and target", 25)

	var (
		legPGHostDSN, legPGInternalDSN string
		tgtPGHostDSN, tgtPGInternalDSN string
		legExtraEnv                    = make(map[string]string)
	)
	{
		var (
			wg             sync.WaitGroup
			legErr, tgtErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			legPG, hostDSN, intDSN, err := startPostgresContainer(ctx, opts.RunID, "legacy", cfg.Legacy.Database, legacyNet, limits)
			if err != nil {
				legErr = &InfraError{Stage: "legacy_postgres", Message: "start legacy postgres", Cause: err}
				return
			}
			env.addContainer(legPG)
			legPGHostDSN = hostDSN
			legPGInternalDSN = intDSN

			if err := ApplySQLDir(ctx, hostDSN, opts.BaseDir, cfg.Legacy.Database.MigrationsDir); err != nil {
				legErr = &InfraError{Stage: "legacy_migrations", Message: "apply legacy SQL migrations", Cause: err}
				return
			}
			if err := ApplySQLFiles(ctx, hostDSN, opts.BaseDir, cfg.Validation.SeedSQL); err != nil {
				legErr = &InfraError{Stage: "legacy_seed", Message: "apply legacy SQL seed", Cause: err}
				return
			}
			for _, ec := range cfg.Legacy.ExtraContainers {
				c, internalURL, err := startExtraContainer(ctx, opts.RunID, ec, legacyNet, limits)
				if err != nil {
					legErr = &InfraError{Stage: "legacy_extra_" + ec.Name, Message: "start legacy extra container", Cause: err}
					return
				}
				env.addContainer(c)
				if ec.EnvURLVar != "" {
					legExtraEnv[ec.EnvURLVar] = internalURL
				}
			}
		}()
		go func() {
			defer wg.Done()
			tgtPG, hostDSN, intDSN, err := startPostgresContainer(ctx, opts.RunID, "target", cfg.Target.Database, targetNet, limits)
			if err != nil {
				tgtErr = &InfraError{Stage: "target_postgres", Message: "start target postgres", Cause: err}
				return
			}
			env.addContainer(tgtPG)
			tgtPGHostDSN = hostDSN
			tgtPGInternalDSN = intDSN

			if err := ApplySQLDir(ctx, hostDSN, opts.BaseDir, cfg.Target.Database.MigrationsDir); err != nil {
				tgtErr = &InfraError{Stage: "target_migrations", Message: "apply target SQL migrations", Cause: err}
				return
			}
			if err := ApplySQLFiles(ctx, hostDSN, opts.BaseDir, cfg.Validation.SeedSQL); err != nil {
				tgtErr = &InfraError{Stage: "target_seed", Message: "apply target SQL seed", Cause: err}
				return
			}
		}()
		wg.Wait()
		if err := errors.Join(legErr, tgtErr); err != nil {
			return nil, err
		}
	}
	env.LegacyPostgresDSN = legPGHostDSN
	env.TargetPostgresDSN = tgtPGHostDSN

	// 4. LocalStack Community + Terraform IaC on Legacy & Target Networks in parallel
	legTFMappedEnv := make(map[string]string)
	tgtTFMappedEnv := make(map[string]string)
	lsRegion := cfg.Infrastructure.LocalStack.Region
	if lsRegion == "" {
		lsRegion = "us-east-1"
	}
	if cfg.Infrastructure.LocalStack.Enabled != nil && *cfg.Infrastructure.LocalStack.Enabled {
		emitStage(opts.Emitter, "localstack_boot", "Starting isolated LocalStack Community containers for legacy and target", 35)
		var (
			wg             sync.WaitGroup
			legErr, tgtErr error
			legLSHostURL   string
			tgtLSHostURL   string
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			c, u, err := startLocalStackContainer(ctx, opts.RunID, "legacy", "legacy-localstack", cfg.Infrastructure.LocalStack, legacyNet, limits)
			if err != nil {
				legErr = &InfraError{Stage: "legacy_localstack", Message: "start legacy LocalStack container", Cause: err}
				return
			}
			env.addContainer(c)
			legLSHostURL = u
		}()
		go func() {
			defer wg.Done()
			c, u, err := startLocalStackContainer(ctx, opts.RunID, "infra", "target-localstack", cfg.Infrastructure.LocalStack, targetNet, limits)
			if err != nil {
				tgtErr = &InfraError{Stage: "localstack", Message: "start target LocalStack container", Cause: err}
				return
			}
			env.addContainer(c)
			tgtLSHostURL = u
		}()
		wg.Wait()
		if err := errors.Join(legErr, tgtErr); err != nil {
			return nil, err
		}
		env.LegacyLocalStackURL = legLSHostURL
		env.LocalStackURL = tgtLSHostURL

		if cfg.Target.Terraform.Enabled {
			var (
				tfWG           sync.WaitGroup
				tgtRes, legRes *TerraformResult
				tgtErr, legErr error
			)
			tfWG.Add(2)
			go func() {
				defer tfWG.Done()
				tgtRes, tgtErr = ApplyTerraformWithNetwork(ctx, cfg.Target.Terraform, opts.BaseDir, tgtLSHostURL, "target-localstack", targetNet.Name, lsRegion, opts.Emitter)
			}()
			go func() {
				defer tfWG.Done()
				legRes, legErr = ApplyTerraformWithNetwork(ctx, cfg.Target.Terraform, opts.BaseDir, legLSHostURL, "legacy-localstack", legacyNet.Name, lsRegion, nil)
			}()
			tfWG.Wait()
			if err := errors.Join(tgtErr, legErr); err != nil {
				return nil, err
			}
			env.TFLocalApplied = tgtRes.Applied
			env.TFLocalResourcesCount = tgtRes.ResourcesCount
			maps.Copy(tgtTFMappedEnv, tgtRes.MappedEnvVars)
			maps.Copy(legTFMappedEnv, legRes.MappedEnvVars)
		}
	}

	// 5 & 6. Legacy and Target Application Containers built and started in parallel
	emitStage(opts.Emitter, "twin_boot", "Building and starting legacy and target application containers", 60)
	legacyRoot := resolveDir(opts.BaseDir, cfg.Legacy.RepoPath)
	legEnv := maps.Clone(cfg.Legacy.Env)
	if legEnv == nil {
		legEnv = make(map[string]string)
	}
	if cfg.Legacy.Database.EnvURLVar != "" {
		legEnv[cfg.Legacy.Database.EnvURLVar] = legPGInternalDSN
	}
	maps.Copy(legEnv, legExtraEnv)
	maps.Copy(legEnv, legTFMappedEnv)
	if env.LegacyLocalStackURL != "" {
		legEnv["AWS_ACCESS_KEY_ID"] = "test"
		legEnv["AWS_SECRET_ACCESS_KEY"] = "test"
		legEnv["AWS_SESSION_TOKEN"] = "test"
		legEnv["AWS_DEFAULT_REGION"] = lsRegion
		legEnv["AWS_REGION"] = lsRegion
		legEnv["AWS_ENDPOINT_URL"] = "http://legacy-localstack:4566"
	}

	targetRoot := opts.TargetDir
	if strings.TrimSpace(targetRoot) == "" {
		targetRoot = resolveDir(opts.BaseDir, cfg.Target.RepoPath)
	}
	tgtEnv := maps.Clone(cfg.Target.Env)
	if tgtEnv == nil {
		tgtEnv = make(map[string]string)
	}
	if cfg.Target.Database.EnvURLVar != "" {
		tgtEnv[cfg.Target.Database.EnvURLVar] = tgtPGInternalDSN
	}
	maps.Copy(tgtEnv, tgtTFMappedEnv)
	if env.LocalStackURL != "" {
		// Force dummy AWS credentials & internal LocalStack endpoint.
		tgtEnv["AWS_ACCESS_KEY_ID"] = "test"
		tgtEnv["AWS_SECRET_ACCESS_KEY"] = "test"
		tgtEnv["AWS_SESSION_TOKEN"] = "test"
		tgtEnv["AWS_DEFAULT_REGION"] = lsRegion
		tgtEnv["AWS_REGION"] = lsRegion
		tgtEnv["AWS_ENDPOINT_URL"] = "http://target-localstack:4566"
	}

	{
		var (
			wg             sync.WaitGroup
			legErr, tgtErr error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			legApp, legURL, err := startAppContainer(ctx, appContainerSpec{
				RunID:        opts.RunID,
				Role:         "legacy",
				NameAlias:    "legacy-app",
				RepoDir:      legacyRoot,
				ContextDir:   cfg.Legacy.ContextDir,
				Dockerfile:   cfg.Legacy.Dockerfile,
				InternalPort: cfg.Legacy.InternalPort,
				Healthcheck:  cfg.Legacy.Healthcheck,
				Env:          legEnv,
				Network:      legacyNet,
				Limits:       limits,
			})
			if err != nil {
				legErr = &InfraError{Stage: "legacy_app", Message: "start legacy app container", Cause: err}
				return
			}
			env.addContainer(legApp)
			env.mu.Lock()
			env.legacyApp = legApp
			env.LegacyURL = legURL
			env.mu.Unlock()
		}()
		go func() {
			defer wg.Done()
			tgtApp, tgtURL, err := startAppContainer(ctx, appContainerSpec{
				RunID:        opts.RunID,
				Role:         "target",
				NameAlias:    "target-app",
				RepoDir:      targetRoot,
				ContextDir:   cfg.Target.ContextDir,
				Dockerfile:   cfg.Target.Dockerfile,
				InternalPort: cfg.Target.InternalPort,
				Healthcheck:  cfg.Target.Healthcheck,
				Env:          tgtEnv,
				Network:      targetNet,
				Limits:       limits,
			})
			if err != nil {
				tgtErr = &InfraError{Stage: "target_app", Message: "start target app container", Cause: err}
				return
			}
			env.addContainer(tgtApp)
			env.mu.Lock()
			env.targetApp = tgtApp
			env.TargetURL = tgtURL
			env.mu.Unlock()
		}()
		wg.Wait()
		if err := errors.Join(legErr, tgtErr); err != nil {
			return nil, err
		}
	}

	emitStage(opts.Emitter, "twin_boot", "Legacy and target twins are healthy and isolated", 70)
	success = true
	return env, nil
}

func (e *TwinEnvironment) addContainer(c testcontainers.Container) {
	if e == nil || c == nil {
		return
	}
	e.mu.Lock()
	e.containers = append(e.containers, c)
	e.mu.Unlock()
}

// LogsTail returns the last N log lines for legacy and target app containers.
func (e *TwinEnvironment) LogsTail(ctx context.Context, maxLines int) ([]string, []string) {
	if maxLines <= 0 {
		maxLines = 50
	}
	leg := readContainerTail(ctx, e.legacyApp, maxLines)
	tgt := readContainerTail(ctx, e.targetApp, maxLines)
	return leg, tgt
}

// Teardown deterministically terminates all containers and removes both internal Docker networks
// in reverse creation order, using a fresh timeout context so cancellation never leaves orphans.
func (e *TwinEnvironment) Teardown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	if e.cleaned {
		e.mu.Unlock()
		return nil
	}
	e.cleaned = true
	containers := append([]testcontainers.Container(nil), e.containers...)
	networks := append([]*testcontainers.DockerNetwork(nil), e.networks...)
	e.mu.Unlock()

	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	var errs []error
	for i := len(containers) - 1; i >= 0; i-- {
		if containers[i] != nil {
			if err := containers[i].Terminate(cleanCtx); err != nil {
				errs = append(errs, fmt.Errorf("terminate container: %w", err))
			}
		}
	}
	for i := len(networks) - 1; i >= 0; i-- {
		if networks[i] != nil {
			if err := networks[i].Remove(cleanCtx); err != nil {
				errs = append(errs, fmt.Errorf("remove network: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// CleanupOrphansByRunID removes any managed containers and Docker networks labeled with mc.run_id=runID.
func CleanupOrphansByRunID(ctx context.Context, runID string) error {
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return fmt.Errorf("create docker client for orphan cleanup: %w", err)
	}
	defer cli.Close()

	f := client.Filters{}.Add("label", "mc.managed=true", "label", "mc.run_id="+runID)
	var errs []error

	cList, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		errs = append(errs, fmt.Errorf("list managed containers: %w", err))
	} else {
		for _, c := range cList.Items {
			if _, err := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
				errs = append(errs, fmt.Errorf("remove container %s: %w", c.ID, err))
			}
		}
	}

	nList, err := cli.NetworkList(ctx, client.NetworkListOptions{Filters: f})
	if err != nil {
		errs = append(errs, fmt.Errorf("list managed networks: %w", err))
	} else {
		for _, n := range nList.Items {
			if _, err := cli.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{}); err != nil {
				errs = append(errs, fmt.Errorf("remove network %s: %w", n.ID, err))
			}
		}
	}

	return errors.Join(errs...)
}

func startPostgresContainer(
	ctx context.Context,
	runID, role string,
	dbCfg config.DatabaseConfig,
	nw *testcontainers.DockerNetwork,
	limits config.ContainerLimitsConfig,
) (testcontainers.Container, string, string, error) {
	img := dbCfg.Image
	if img == "" {
		img = "postgres:16-alpine"
	}
	dbName := dbCfg.DBName
	if dbName == "" {
		dbName = "orders_db"
	}
	user := dbCfg.User
	if user == "" {
		user = "orders_user"
	}
	pass := dbCfg.Password
	if pass == "" {
		pass = "orders_test_password"
	}
	alias := role + "-postgres"

	req := testcontainers.ContainerRequest{
		Image:        img,
		ExposedPorts: []string{"5432/tcp"},
		Env: map[string]string{
			"POSTGRES_DB":       dbName,
			"POSTGRES_USER":     user,
			"POSTGRES_PASSWORD": pass,
		},
		Labels:         twinLabels(runID, role),
		Networks:       []string{nw.Name},
		NetworkAliases: map[string][]string{nw.Name: {alias}},
		WaitingFor: wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).
			WithStartupTimeout(60 * time.Second),
		HostConfigModifier: applyContainerLimits(limits),
	}

	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		return nil, "", "", err
	}

	host, err := c.Host(ctx)
	if err != nil {
		_ = c.Terminate(context.Background())
		return nil, "", "", err
	}
	port, err := c.MappedPort(ctx, "5432/tcp")
	if err != nil {
		_ = c.Terminate(context.Background())
		return nil, "", "", err
	}

	hostDSN := fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, pass, host, port.Port(), dbName)
	internalDSN := fmt.Sprintf("postgres://%s:%s@%s:5432/%s?sslmode=disable", user, pass, alias, dbName)
	return c, hostDSN, internalDSN, nil
}

func startLocalStackContainer(
	ctx context.Context,
	runID string,
	role string,
	alias string,
	lsCfg config.LocalStackConfig,
	nw *testcontainers.DockerNetwork,
	limits config.ContainerLimitsConfig,
) (testcontainers.Container, string, error) {
	img := lsCfg.Image
	if img == "" {
		img = "localstack/localstack:3.8"
	}
	services := strings.Join(lsCfg.Services, ",")
	if services == "" {
		services = "sqs,s3,dynamodb"
	}
	timeout := time.Duration(lsCfg.StartupTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 90 * time.Second
	}

	req := testcontainers.ContainerRequest{
		Image:        img,
		ExposedPorts: []string{"4566/tcp"},
		Env: map[string]string{
			"SERVICES":              services,
			"DEFAULT_REGION":        lsCfg.Region,
			"EAGER_SERVICE_LOADING": "1",
		},
		Labels:         twinLabels(runID, role),
		Networks:       []string{nw.Name},
		NetworkAliases: map[string][]string{nw.Name: {alias}},
		WaitingFor: wait.ForHTTP("/_localstack/health").
			WithPort("4566/tcp").
			WithStatusCodeMatcher(func(status int) bool { return status == http.StatusOK }).
			WithStartupTimeout(timeout),
		HostConfigModifier: applyContainerLimits(limits),
	}

	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		return nil, "", err
	}

	host, err := c.Host(ctx)
	if err != nil {
		_ = c.Terminate(context.Background())
		return nil, "", err
	}
	port, err := c.MappedPort(ctx, "4566/tcp")
	if err != nil {
		_ = c.Terminate(context.Background())
		return nil, "", err
	}
	return c, fmt.Sprintf("http://%s:%s", host, port.Port()), nil
}

func startExtraContainer(
	ctx context.Context,
	runID string,
	ec config.ExtraContainerConfig,
	nw *testcontainers.DockerNetwork,
	limits config.ContainerLimitsConfig,
) (testcontainers.Container, string, error) {
	portStr := strconv.Itoa(ec.InternalPort) + "/tcp"
	req := testcontainers.ContainerRequest{
		Image:              ec.Image,
		ExposedPorts:       []string{portStr},
		Labels:             twinLabels(runID, "legacy"),
		Networks:           []string{nw.Name},
		NetworkAliases:     map[string][]string{nw.Name: {ec.Name}},
		WaitingFor:         wait.ForListeningPort(portStr).WithStartupTimeout(60 * time.Second),
		HostConfigModifier: applyContainerLimits(limits),
	}
	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		return nil, "", err
	}
	return c, fmt.Sprintf("%s:%d", ec.Name, ec.InternalPort), nil
}

type appContainerSpec struct {
	RunID        string
	Role         string
	NameAlias    string
	RepoDir      string
	ContextDir   string
	Dockerfile   string
	InternalPort int
	Healthcheck  config.HealthcheckConfig
	Env          map[string]string
	Network      *testcontainers.DockerNetwork
	Limits       config.ContainerLimitsConfig
}

func startAppContainer(ctx context.Context, spec appContainerSpec) (testcontainers.Container, string, error) {
	ctxPath := spec.RepoDir
	if spec.ContextDir != "" && spec.ContextDir != "." {
		ctxPath = filepath.Join(spec.RepoDir, spec.ContextDir)
	}
	dockerfile := spec.Dockerfile
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}

	portProto := strconv.Itoa(spec.InternalPort) + "/tcp"
	hcPath := spec.Healthcheck.Path
	if hcPath == "" {
		hcPath = "/healthz"
	}
	expectedStatus := spec.Healthcheck.ExpectedStatus
	if expectedStatus == 0 {
		expectedStatus = 200
	}
	hcTimeout := time.Duration(spec.Healthcheck.TimeoutSeconds) * time.Second
	if hcTimeout <= 0 {
		hcTimeout = 60 * time.Second
	}
	hcInterval := time.Duration(spec.Healthcheck.IntervalMS) * time.Millisecond
	if hcInterval <= 0 {
		hcInterval = 500 * time.Millisecond
	}

	req := testcontainers.ContainerRequest{
		FromDockerfile: testcontainers.FromDockerfile{
			Context:    ctxPath,
			Dockerfile: dockerfile,
		},
		ExposedPorts:   []string{portProto},
		Env:            spec.Env,
		Labels:         twinLabels(spec.RunID, spec.Role),
		Networks:       []string{spec.Network.Name},
		NetworkAliases: map[string][]string{spec.Network.Name: {spec.NameAlias}},
		WaitingFor: wait.ForHTTP(hcPath).
			WithPort(portProto).
			WithStatusCodeMatcher(func(status int) bool { return status == expectedStatus }).
			WithPollInterval(hcInterval).
			WithStartupTimeout(hcTimeout),
		HostConfigModifier: applyContainerLimits(spec.Limits),
	}

	c, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		return nil, "", err
	}

	host, err := c.Host(ctx)
	if err != nil {
		_ = c.Terminate(context.Background())
		return nil, "", err
	}
	mappedPort, err := c.MappedPort(ctx, portProto)
	if err != nil {
		_ = c.Terminate(context.Background())
		return nil, "", err
	}
	return c, fmt.Sprintf("http://%s:%s", host, mappedPort.Port()), nil
}

func applyContainerLimits(limits config.ContainerLimitsConfig) func(*container.HostConfig) {
	return func(hc *container.HostConfig) {
		memBytes := int64(limits.MemoryMB) * 1024 * 1024
		if memBytes <= 0 {
			memBytes = 1024 * 1024 * 1024
		}
		nanoCPUs := int64(limits.CPUs * 1e9)
		if nanoCPUs <= 0 {
			nanoCPUs = 1_500_000_000
		}
		pids := int64(limits.PIDsLimit)
		if pids <= 0 {
			pids = 256
		}
		hc.Resources = container.Resources{
			Memory:     memBytes,
			MemorySwap: memBytes,
			NanoCPUs:   nanoCPUs,
			PidsLimit:  &pids,
		}
		hc.SecurityOpt = append(hc.SecurityOpt, "no-new-privileges:true")
	}
}

func twinLabels(runID, role string) map[string]string {
	return map[string]string{
		"mc.managed": "true",
		"mc.run_id":  runID,
		"mc.role":    role,
	}
}

func resolveDir(baseDir, p string) string {
	if filepath.IsAbs(p) || baseDir == "" {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(baseDir, p))
}

func readContainerTail(ctx context.Context, c testcontainers.Container, maxLines int) []string {
	if c == nil {
		return []string{}
	}
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	rc, err := c.Logs(logCtx)
	if err != nil {
		return []string{}
	}
	defer rc.Close()

	raw, err := io.ReadAll(io.LimitReader(rc, 256<<10))
	if err != nil {
		return []string{}
	}

	var lines []string
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(stripDockerLogHeader(sc.Text()))
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	if lines == nil {
		return []string{}
	}
	return lines
}

func stripDockerLogHeader(s string) string {
	if len(s) >= 8 && (s[0] == 1 || s[0] == 2) && s[1] == 0 && s[2] == 0 && s[3] == 0 {
		return s[8:]
	}
	return s
}

func emitStage(em *ipc.Emitter, stage, msg string, pct int) {
	if em != nil {
		_ = em.EmitProgress(stage, msg, pct)
	}
}

func ensureRyukSELinuxConfig() {
	if os.Getenv("TESTCONTAINERS_RYUK_CONTAINER_PRIVILEGED") != "" {
		return
	}
	raw, err := os.ReadFile("/sys/fs/selinux/enforce")
	if err == nil && strings.TrimSpace(string(raw)) == "1" {
		_ = os.Setenv("TESTCONTAINERS_RYUK_CONTAINER_PRIVILEGED", "true")
	}
}
