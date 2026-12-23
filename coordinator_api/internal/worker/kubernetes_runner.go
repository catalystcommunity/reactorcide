package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/catalystcommunity/app-utils-go/logging"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

const (
	kubernetesWorkflowOutputReader = "workflow-output-reader"
	maxKubernetesWorkflowOutput    = 1 << 20
)

type podCommandExecutor func(ctx context.Context, podName, containerName string, command []string, stdout, stderr io.Writer) error

// KubernetesRunner implements JobRunner using Kubernetes Jobs
// It creates K8s Job resources and streams logs directly via the K8s API
// to ensure secret masking is applied before logs reach any aggregator.
type KubernetesRunner struct {
	clientset      kubernetes.Interface
	restConfig     *rest.Config
	namespace      string
	serviceAccount string
	runnerImage    string
	dindImage      string
	// imagePullSecrets is the operator's global list, added to every job pod.
	imagePullSecrets []string
	// allowedJobImagePullSecrets is the operator allowlist for job-requested
	// names. A job-level name must be in this list or in imagePullSecrets;
	// with both empty every job-level request is rejected (secure default).
	allowedJobImagePullSecrets []string
	builder                    BuilderConfig
	execInPod                  podCommandExecutor
	workflowOutputMu           sync.Mutex
	workflowOutputs            map[string]string
	// metricsSource overrides the REST-backed resource-metrics reads; nil
	// means the clientset's own REST client (see kubernetes_metrics.go).
	metricsSource kubernetesMetricsSource
	// metricsAPIRegistered caches a positive discovery answer for
	// metrics.k8s.io, guarded by metricsAPIMu.
	metricsAPIMu         sync.Mutex
	metricsAPIRegistered bool
	// summaryCache shares one kubelet stats summary per node between jobs
	// and between the CPU fallback and the storage path (kubernetes_metrics.go).
	summaryCache kubeletSummaryCache
	// resourceScope selects where CPU and memory go: "pod" (spec.resources,
	// shared by the job container and its buildkit/DinD sidecars),
	// "container" (the job container only), or "auto"/"" (probe the API
	// server once, see usePodLevelResources).
	resourceScope     string
	resourceScopeOnce sync.Once
	podLevelResources bool
	startupTimeout    time.Duration
	autoscalingMode   string
	// capacityNodeSelector selects the nodes that count toward the
	// admission capacity. Nil or empty selects every node.
	capacityNodeSelector labels.Selector
	// scheduling is the node selector, tolerations, and affinity of job
	// pods. The image pre-seed DaemonSet uses the same values
	// (kubernetes_preseed.go).
	scheduling kubernetesJobScheduling
	// preseed configures the image pre-seed DaemonSet.
	preseed kubernetesPreseedConfig
	// preseedPollInterval replaces the DaemonSet poll interval in tests.
	preseedPollInterval time.Duration
}

// Job resource scopes (REACTORCIDE_K8S_JOB_RESOURCE_SCOPE).
const (
	ResourceScopeAuto      = "auto"
	ResourceScopePod       = "pod"
	ResourceScopeContainer = "container"
)

// KubernetesRunnerConfig holds configuration for the K8s runner
type KubernetesRunnerConfig struct {
	Namespace        string   // Namespace for job pods (default: current namespace)
	ServiceAccount   string   // Service account for job pods (default: "default")
	RunnerImage      string   // Default runner image if job doesn't specify one
	DindImage        string   // Docker-in-Docker sidecar image (default: "docker:27-dind")
	ImagePullSecrets []string // Image pull secrets added to every job pod
	// AllowedJobImagePullSecrets lists Secret names a job may request via
	// image_pull_secrets in addition to ImagePullSecrets above.
	AllowedJobImagePullSecrets []string
	NodeName                   string // Node to schedule job pods on (for workspace sharing via HostPath)
	// ResourceScope is ResourceScopeAuto (default), ResourceScopePod, or
	// ResourceScopeContainer. See KubernetesRunner.resourceScope.
	ResourceScope string
	// StartupTimeout limits the wait for the main container to start. Zero uses 30 minutes.
	StartupTimeout time.Duration
	// AutoscalingMode is "auto" (use autoscaler events) or "disabled".
	AutoscalingMode string
	// Kubeconfig is a kubeconfig file path for a remote cluster. Empty uses
	// the in-cluster config. KubeContext selects a context in that file.
	Kubeconfig  string
	KubeContext string
	// CapacityNodeSelector is a label selector for the nodes that count
	// toward the admission capacity (see kubernetes_capacity.go).
	CapacityNodeSelector string
	// JobNodeSelector, JobTolerations, and JobAffinity go on every job pod
	// and on the image pre-seed DaemonSet.
	JobNodeSelector map[string]string
	JobTolerations  []corev1.Toleration
	JobAffinity     *corev1.Affinity
	// Preseed configures the image pre-seed DaemonSet. Zero values use
	// the defaults (kubernetes_preseed.go).
	Preseed kubernetesPreseedConfig
}

// NewKubernetesRunner creates a new Kubernetes-based job runner
// It automatically detects if running in-cluster and uses the appropriate config
func NewKubernetesRunner() (*KubernetesRunner, error) {
	cfg := KubernetesRunnerConfig{
		Namespace:       os.Getenv("REACTORCIDE_K8S_JOB_NAMESPACE"),
		ServiceAccount:  os.Getenv("REACTORCIDE_K8S_JOB_SERVICE_ACCOUNT"),
		DindImage:       os.Getenv("REACTORCIDE_DIND_IMAGE"),
		ResourceScope:   os.Getenv("REACTORCIDE_K8S_JOB_RESOURCE_SCOPE"),
		AutoscalingMode: os.Getenv("REACTORCIDE_K8S_JOB_AUTOSCALING"),
		Kubeconfig:      os.Getenv("REACTORCIDE_K8S_KUBECONFIG"),
		KubeContext:     os.Getenv("REACTORCIDE_K8S_CONTEXT"),
		// The label selector of the nodes that count toward admission capacity.
		CapacityNodeSelector: os.Getenv("REACTORCIDE_K8S_CAPACITY_NODE_SELECTOR"),
	}
	if raw := os.Getenv("REACTORCIDE_K8S_JOB_STARTUP_TIMEOUT"); raw != "" {
		duration, err := time.ParseDuration(raw)
		if err != nil || duration <= 0 {
			return nil, fmt.Errorf("REACTORCIDE_K8S_JOB_STARTUP_TIMEOUT must be a positive duration")
		}
		cfg.StartupTimeout = duration
	}
	cfg.ImagePullSecrets = splitSecretNameList(os.Getenv("REACTORCIDE_K8S_JOB_IMAGE_PULL_SECRETS"))
	cfg.AllowedJobImagePullSecrets = splitSecretNameList(os.Getenv("REACTORCIDE_K8S_JOB_ALLOWED_IMAGE_PULL_SECRETS"))
	scheduling, err := loadKubernetesJobScheduling(os.Getenv)
	if err != nil {
		return nil, err
	}
	cfg.JobNodeSelector, cfg.JobTolerations, cfg.JobAffinity = scheduling.nodeSelector, scheduling.tolerations, scheduling.affinity
	if cfg.Preseed, err = loadKubernetesPreseedConfig(os.Getenv); err != nil {
		return nil, err
	}
	return NewKubernetesRunnerWithConfig(cfg)
}

// NewKubernetesRunnerWithConfig creates a KubernetesRunner with custom configuration
func NewKubernetesRunnerWithConfig(cfg KubernetesRunnerConfig) (*KubernetesRunner, error) {
	if cfg.AutoscalingMode != "" && cfg.AutoscalingMode != "auto" && cfg.AutoscalingMode != "disabled" {
		return nil, fmt.Errorf("Kubernetes job autoscaling mode must be auto or disabled")
	}
	if cfg.StartupTimeout < 0 {
		return nil, fmt.Errorf("startup timeout must not be negative")
	}
	cluster, err := loadKubernetesClusterConfig(cfg.Kubeconfig, cfg.KubeContext)
	if err != nil {
		return nil, err
	}
	config := cluster.rest
	capacityNodes, err := labels.Parse(cfg.CapacityNodeSelector)
	if err != nil {
		return nil, fmt.Errorf("REACTORCIDE_K8S_CAPACITY_NODE_SELECTOR is not a valid label selector: %w", err)
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	// Determine namespace
	namespace := cfg.Namespace
	if namespace == "" && !cluster.inCluster {
		namespace = cluster.namespace
	}
	if namespace == "" {
		// Try to get namespace from service account
		nsBytes, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
		if err != nil {
			namespace = "default"
		} else {
			namespace = strings.TrimSpace(string(nsBytes))
		}
	}

	serviceAccount := cfg.ServiceAccount
	if serviceAccount == "" {
		serviceAccount = "default"
	}

	dindImage := cfg.DindImage
	if dindImage == "" {
		dindImage = "docker:27-dind"
	}

	return &KubernetesRunner{
		clientset:                  clientset,
		restConfig:                 config,
		namespace:                  namespace,
		serviceAccount:             serviceAccount,
		runnerImage:                cfg.RunnerImage,
		dindImage:                  dindImage,
		imagePullSecrets:           cfg.ImagePullSecrets,
		allowedJobImagePullSecrets: cfg.AllowedJobImagePullSecrets,
		builder:                    LoadBuilderConfig(),
		workflowOutputs:            make(map[string]string),
		resourceScope:              strings.ToLower(strings.TrimSpace(cfg.ResourceScope)),
		startupTimeout:             cfg.StartupTimeout,
		autoscalingMode:            cfg.AutoscalingMode,
		capacityNodeSelector:       capacityNodes,
		scheduling: kubernetesJobScheduling{
			nodeSelector: cfg.JobNodeSelector,
			tolerations:  cfg.JobTolerations,
			affinity:     cfg.JobAffinity,
		},
		preseed: cfg.Preseed.withDefaults(),
	}, nil
}

// resourceProbeJobName names the server-side dry-run Job that
// usePodLevelResources creates. A dry run persists nothing.
const resourceProbeJobName = "reactorcide-pod-resources-probe"

// usePodLevelResources reports whether job CPU and memory go in the pod's
// spec.resources. Pod-level resources (KEP-2837, beta and on by default
// since Kubernetes 1.34) give the job container and its buildkit/DinD
// sidecars one shared budget. An API server with the PodLevelResources
// feature gate off drops the field without an error, which would leave the
// pod with no limits at all. In auto mode the runner therefore creates one
// server-side dry-run Job with pod-level resources and checks that the
// field survives. Any probe failure selects container-level resources.
func (kr *KubernetesRunner) usePodLevelResources(ctx context.Context) bool {
	switch kr.resourceScope {
	case ResourceScopePod:
		return true
	case ResourceScopeContainer:
		return false
	}
	kr.resourceScopeOnce.Do(func() {
		kr.podLevelResources = kr.probePodLevelResources(ctx)
		logging.Log.WithField("pod_level_resources", kr.podLevelResources).Info("Kubernetes job resource scope detected")
	})
	return kr.podLevelResources
}

func (kr *KubernetesRunner) probePodLevelResources(ctx context.Context) bool {
	probeCPU := *resource.NewMilliQuantity(100, resource.DecimalSI)
	probe := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: resourceProbeJobName, Namespace: kr.namespace},
		Spec: batchv1.JobSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Resources: &corev1.ResourceRequirements{
						Limits: corev1.ResourceList{corev1.ResourceCPU: probeCPU},
					},
					Containers: []corev1.Container{{Name: "probe", Image: "busybox:1.36"}},
				},
			},
		},
	}
	created, err := kr.clientset.BatchV1().Jobs(kr.namespace).Create(ctx, probe, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	// A client that ignores DryRun (client-go's fake) really creates the
	// probe. Remove it; against a real API server this is a harmless 404.
	_ = kr.clientset.BatchV1().Jobs(kr.namespace).Delete(ctx, resourceProbeJobName, metav1.DeleteOptions{})
	if err != nil {
		logging.Log.WithError(err).Warn("Pod-level resources probe failed; using container-level job resources")
		return false
	}
	return created.Spec.Template.Spec.Resources != nil && len(created.Spec.Template.Spec.Resources.Limits) > 0
}

// splitSecretNameList parses a comma-separated Secret name list from an
// environment value, trimming whitespace and dropping empty entries.
func splitSecretNameList(value string) []string {
	var names []string
	for _, name := range strings.Split(strings.TrimSpace(value), ",") {
		name = strings.TrimSpace(name)
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// SpawnJob creates and starts a Kubernetes Job resource
func (kr *KubernetesRunner) SpawnJob(ctx context.Context, config *JobConfig) (string, error) {
	logger := logging.Log.WithField("job_id", config.JobID)

	// Validate configuration
	if err := kr.validateConfig(config); err != nil {
		return "", fmt.Errorf("invalid job configuration: %w", err)
	}

	// Generate unique job name
	jobName := fmt.Sprintf("reactorcide-job-%s-%s", config.JobID, uuid.New().String()[:8])

	// Build environment variables
	envVars := make([]corev1.EnvVar, 0, len(config.Env)+4)
	if _, ok := config.Env["HOME"]; !ok {
		// Set HOME to a writable directory so tools (git, go, etc.) work under UID 1001
		envVars = append(envVars, corev1.EnvVar{
			Name:  "HOME",
			Value: "/home/runner",
		})
	}
	// Mark all directories as git safe.directory so git works when emptyDir
	// mount points are root-owned but the process runs as UID 1001
	envVars = append(envVars,
		corev1.EnvVar{Name: "GIT_CONFIG_COUNT", Value: "1"},
		corev1.EnvVar{Name: "GIT_CONFIG_KEY_0", Value: "safe.directory"},
		corev1.EnvVar{Name: "GIT_CONFIG_VALUE_0", Value: "*"},
	)
	for key, value := range config.Env {
		envVars = append(envVars, corev1.EnvVar{
			Name:  key,
			Value: value,
		})
	}

	// Build resource requirements. Values are quantity strings parsed by
	// internal/resources (see JobConfig's doc comments), not by
	// resource.ParseQuantity -- that keeps our own grammar (e.g. "4GB") in
	// play for the Kubernetes runner too. The parsed millicores/bytes are
	// turned into resource.Quantity via NewMilliQuantity/NewQuantity, which
	// is why this runner still imports k8s.io/apimachinery: it's intrinsic
	// to building a pod spec, not to string parsing. Memory is limit-only --
	// no memory request is set, mirroring JobConfig/the Job model (a pure
	// ceiling, not a reservation). CPU sets both a real request and limit,
	// unlike the Docker runner where the request is only advisory. With
	// pod-level resources (see usePodLevelResources) the same values go in
	// spec.resources instead, so the job container and its sidecars share
	// them.
	resourceReqs := corev1.ResourceRequirements{}
	if config.CPURequest != "" || config.CPULimit != "" || config.MemoryLimit != "" {
		resourceReqs.Limits = corev1.ResourceList{}
		resourceReqs.Requests = corev1.ResourceList{}

		if config.CPURequest != "" {
			millicores, err := resources.CPUMillicores(config.CPURequest)
			if err != nil {
				logger.WithError(err).Warn("Failed to parse CPU request, ignoring")
			} else {
				resourceReqs.Requests[corev1.ResourceCPU] = *resource.NewMilliQuantity(millicores, resource.DecimalSI)
			}
		}

		if config.CPULimit != "" {
			millicores, err := resources.CPUMillicores(config.CPULimit)
			if err != nil {
				logger.WithError(err).Warn("Failed to parse CPU limit, ignoring")
			} else {
				resourceReqs.Limits[corev1.ResourceCPU] = *resource.NewMilliQuantity(millicores, resource.DecimalSI)
			}
		}

		if config.MemoryLimit != "" {
			memBytes, err := resources.MemoryBytes(config.MemoryLimit)
			if err != nil {
				logger.WithError(err).Warn("Failed to parse memory limit, ignoring")
			} else {
				resourceReqs.Limits[corev1.ResourceMemory] = *resource.NewQuantity(memBytes, resource.BinarySI)
			}
		}

		if len(resourceReqs.Requests) == 0 {
			resourceReqs.Requests = nil
		}
	}

	user, err := DefaultRunAsUser(config.RunAsUser)
	if err != nil {
		return "", fmt.Errorf("invalid run-as user: %w", err)
	}
	uidPart := strings.SplitN(user, ":", 2)[0]
	userID, err := strconv.ParseInt(uidPart, 10, 64)
	if err != nil {
		return "", fmt.Errorf("invalid run-as user %q: %w", user, err)
	}
	gidPart := uidPart
	if parts := strings.SplitN(user, ":", 2); len(parts) == 2 && parts[1] != "" {
		gidPart = parts[1]
	}
	runAsNonRoot := userID != 0
	runAsUser := &userID
	needsDocker := HasCapability(config.Capabilities, CapabilityDocker)
	if needsDocker {
		logger.Info("Docker capability requested: adding DinD sidecar")
	}
	if HasCapability(config.Capabilities, CapabilityBuilder) {
		logger.Info("Builder capability requested: adding buildkit sidecar")
	}
	logger.WithField("user", user).Info("Running container with configured user")

	// CPU and memory go on the pod when the cluster supports it, else on the
	// job container. The GPU limit below always goes on the job container:
	// pod-level resources accept only cpu, memory, and hugepages.
	var podResources *corev1.ResourceRequirements
	containerResources := resourceReqs
	if (len(resourceReqs.Limits) > 0 || len(resourceReqs.Requests) > 0) && kr.usePodLevelResources(ctx) {
		podReqs := resourceReqs
		podResources = &podReqs
		containerResources = corev1.ResourceRequirements{}
		logger.Info("Using pod-level resources shared by the job container and its sidecars")
	}
	// Ephemeral storage always goes on the job container: pod-level resources
	// do not accept it.
	applyEphemeralStorage(&containerResources, config, logger)

	// Build pod spec
	prepareEnv := []corev1.EnvVar{
		{Name: "REACTORCIDE_CODE_DIR", Value: defaultJobCodeDir(config.Env["REACTORCIDE_CODE_DIR"])},
		{Name: "REACTORCIDE_JOB_DIR", Value: defaultJobDir(config.Env["REACTORCIDE_CODE_DIR"], config.Env["REACTORCIDE_JOB_DIR"])},
		{Name: "REACTORCIDE_WORKING_DIR", Value: config.WorkingDir},
	}
	prepareWorkspace := corev1.Container{
		Name:    "prepare-workspace",
		Image:   "busybox:1.36",
		Command: []string{"sh", "-c", `set -eu; mkdir -p "$REACTORCIDE_CODE_DIR" "$REACTORCIDE_JOB_DIR"; if [ -n "$REACTORCIDE_WORKING_DIR" ]; then mkdir -p "$REACTORCIDE_WORKING_DIR"; fi; chmod -R 0777 /job /workspace /home/runner`},
		Env:     prepareEnv,
		SecurityContext: &corev1.SecurityContext{
			RunAsUser:    int64Ptr(0),
			RunAsNonRoot: boolPtr(false),
		},
		VolumeMounts: []corev1.VolumeMount{
			{
				Name:      "job",
				MountPath: "/job",
			},
			{
				Name:      "workspace",
				MountPath: "/workspace",
			},
			{
				Name:      "home",
				MountPath: "/home/runner",
			},
		},
	}
	// Job files (WP15, kubernetes_artifacts.go), for example the
	// quarantined tests file.
	if skipped := addKubernetesJobFiles(&prepareWorkspace, config.JobFiles); len(skipped) > 0 {
		logger.WithField("files", skipped).Warn("Job files were not given to the Kubernetes job (bad name or too large)")
	}
	podSpec := corev1.PodSpec{
		RestartPolicy:      corev1.RestartPolicyNever,
		ServiceAccountName: kr.serviceAccount,
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: &runAsNonRoot,
		},
		Resources:      podResources,
		NodeSelector:   kr.scheduling.nodeSelectorForArch(config.Arch),
		Tolerations:    kr.scheduling.tolerationsCopy(),
		Affinity:       kr.scheduling.affinityCopy(),
		InitContainers: []corev1.Container{prepareWorkspace},
		Containers: []corev1.Container{
			{
				Name:            "job",
				Image:           config.Image,
				ImagePullPolicy: jobImagePullPolicy(config.Image),
				Command:         config.Command,
				WorkingDir:      config.WorkingDir,
				Env:             envVars,
				Resources:       containerResources,
				SecurityContext: &corev1.SecurityContext{
					RunAsUser: runAsUser,
				},
				VolumeMounts: []corev1.VolumeMount{
					{
						Name:      "job",
						MountPath: "/job",
					},
					{
						Name:      "workspace",
						MountPath: "/workspace",
					},
					{
						Name:      "home",
						MountPath: "/home/runner",
					},
				},
			},
		},
		Volumes: []corev1.Volume{
			{
				Name: "job",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
			{
				Name: "workspace",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
			{
				Name: "home",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
		},
	}
	// Egress control (kubernetes_egress.go): before any Secret is created.
	if err := prepareKubernetesEgress(&podSpec, config); err != nil {
		return "", err
	}
	if err := applyMemoryScratch(&podSpec, config.MemoryScratch); err != nil {
		return "", err
	}
	// The reader container reads /job after the main container ends: the
	// workflow output of a workflow job, and /job/artifacts of every job
	// that has artifacts (REACTORCIDE_ARTIFACTS_DIR, set by the worker when
	// the lease has artifacts; kubernetes_artifacts.go).
	if config.Env["RC_WF_OUTPUT_FILE"] != "" || config.Env[kubernetesArtifactsDirEnv] != "" {
		podSpec.Containers = append(podSpec.Containers, corev1.Container{
			Name:            kubernetesWorkflowOutputReader,
			Image:           "busybox:1.36",
			ImagePullPolicy: corev1.PullIfNotPresent,
			Command:         []string{"sh", "-c", `trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done`},
			SecurityContext: &corev1.SecurityContext{
				RunAsUser: runAsUser,
			},
			VolumeMounts: []corev1.VolumeMount{
				{
					Name:      "job",
					MountPath: "/job",
				},
			},
		})
	}

	var vcsAuthSecretName string
	if config.VCSAuth != nil {
		vcsAuthSecretName = jobName + "-vcs-auth"
		if err := kr.createVCSAuthSecret(ctx, vcsAuthSecretName, config); err != nil {
			return "", err
		}
		copyVCSAuth := corev1.Container{
			Name:  "copy-vcs-auth",
			Image: "busybox:1.36",
			Command: []string{"sh", "-c", fmt.Sprintf(
				`set -eu; mkdir -p /auth; cp /auth-src/gitconfig /auth/gitconfig; cp /auth-src/credentials /auth/credentials; chmod 0700 /auth; chmod 0600 /auth/gitconfig /auth/credentials; chown %s:%s /auth /auth/gitconfig /auth/credentials`,
				uidPart,
				gidPart,
			)},
			SecurityContext: &corev1.SecurityContext{
				RunAsUser:    int64Ptr(0),
				RunAsNonRoot: boolPtr(false),
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "vcs-auth-src", MountPath: "/auth-src", ReadOnly: true},
				{Name: "vcs-auth", MountPath: "/auth"},
			},
		}
		podSpec.InitContainers = append(podSpec.InitContainers, copyVCSAuth)
		podSpec.Volumes = append(podSpec.Volumes,
			corev1.Volume{
				Name: "vcs-auth-src",
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{
						SecretName: vcsAuthSecretName,
					},
				},
			},
			corev1.Volume{
				Name: "vcs-auth",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			},
		)
		podSpec.Containers[0].VolumeMounts = append(podSpec.Containers[0].VolumeMounts, corev1.VolumeMount{
			Name:      "vcs-auth",
			MountPath: config.VCSAuth.ContainerDir,
		})
	}

	// Add image pull secrets: the operator's global list first, then the
	// job's approved names, deduplicated with order preserved. Pod-level, so
	// the references apply to the main container, init containers, and
	// sidecars. Names only — the worker never reads Secret data.
	for _, secret := range CombineImagePullSecrets(kr.imagePullSecrets, config.ImagePullSecrets) {
		podSpec.ImagePullSecrets = append(podSpec.ImagePullSecrets, corev1.LocalObjectReference{
			Name: secret,
		})
	}

	// Handle GPU capability
	for _, cap := range config.Capabilities {
		if cap == CapabilityGPU {
			if podSpec.Containers[0].Resources.Limits == nil {
				podSpec.Containers[0].Resources.Limits = corev1.ResourceList{}
			}
			podSpec.Containers[0].Resources.Limits["nvidia.com/gpu"] = resource.MustParse("1")
			logger.Info("GPU capability enabled: requesting nvidia.com/gpu=1")
		}
	}

	// Handle Builder capability: inject buildkitd native sidecar. The job
	// container stays unprivileged; the privilege lives on the sidecar only.
	if HasCapability(config.Capabilities, CapabilityBuilder) {
		always := corev1.ContainerRestartPolicyAlways

		// Image, arguments, mounts, security context, and the cache
		// namespace and write mode of the coordinator: builder_cache.go.
		image := kr.builder.image()
		sidecarArgs := kr.builder.sidecarArgs()
		sidecarMounts, sidecarVolumes := kr.builder.kubernetesBuilderVolumes(config.Cache)

		builderSidecar := corev1.Container{
			Name:            "builder",
			Image:           image,
			Args:            sidecarArgs,
			SecurityContext: kr.builder.kubernetesBuilderSecurityContext(),
			VolumeMounts:    sidecarMounts,
			RestartPolicy:   &always,
			StartupProbe: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					TCPSocket: &corev1.TCPSocketAction{
						Port: intstr.FromInt32(int32(BuilderSidecarPort)),
					},
				},
				PeriodSeconds:    1,
				FailureThreshold: 30,
			},
		}
		podSpec.InitContainers = append(podSpec.InitContainers, builderSidecar)
		podSpec.Volumes = append(podSpec.Volumes, sidecarVolumes...)

		// Point the job at the sidecar — same env var across runners.
		podSpec.Containers[0].Env = append(podSpec.Containers[0].Env, corev1.EnvVar{
			Name:  BuilderHostEnv,
			Value: fmt.Sprintf("tcp://localhost:%d", BuilderSidecarPort),
		})

		logger.WithField("builder_image", image).Info("Builder sidecar configured")
	}

	// Handle Docker capability: inject DinD native sidecar
	if needsDocker {
		priv := true
		always := corev1.ContainerRestartPolicyAlways

		dindSidecar := corev1.Container{
			Name:  "docker-daemon",
			Image: kr.dindImage,
			Args:  []string{"--host=tcp://0.0.0.0:2375"},
			Env: []corev1.EnvVar{
				{Name: "DOCKER_TLS_CERTDIR", Value: ""},
			},
			SecurityContext: &corev1.SecurityContext{
				Privileged:   &priv,
				RunAsUser:    int64Ptr(0),
				RunAsNonRoot: boolPtr(false),
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "docker-storage", MountPath: "/var/lib/docker"},
			},
			RestartPolicy: &always,
			StartupProbe: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					TCPSocket: &corev1.TCPSocketAction{
						Port: intstr.FromInt32(2375),
					},
				},
				PeriodSeconds:    1,
				FailureThreshold: 30,
			},
		}
		podSpec.InitContainers = append(podSpec.InitContainers, dindSidecar)

		// Add DOCKER_HOST to main container so docker CLI connects to sidecar
		podSpec.Containers[0].Env = append(podSpec.Containers[0].Env, corev1.EnvVar{
			Name:  "DOCKER_HOST",
			Value: "tcp://localhost:2375",
		})

		// Add docker-storage volume for DinD overlay data
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: "docker-storage",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		})

		logger.WithField("dind_image", kr.dindImage).Info("DinD sidecar configured")
	}

	// TTL for automatic cleanup (1 hour after completion)
	ttlSeconds := int32(3600)

	// Enforce the job's configured timeout at the pod level so it's authoritative
	// (the lease/heartbeat path is best-effort). nil = no deadline when unset.
	// The worker enforces timeout_seconds from the start of the main
	// container (coordinatorworker enforceTimeout) and reports "timeout".
	// The Job deadline counts from Job start, which includes scheduling and
	// the image pull. It is only a backstop for a lost worker, so it adds
	// the startup timeout and a stop allowance, and the worker fires first.
	var activeDeadline *int64
	if config.TimeoutSeconds > 0 {
		d := int64(config.TimeoutSeconds) + int64(kr.podStartupTimeout().Seconds()) + kubernetesDeadlineAllowanceSeconds
		activeDeadline = &d
	}

	// Create the Job resource
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: kr.namespace,
			Labels: map[string]string{
				"reactorcide.io/job-id":    config.JobID,
				"reactorcide.io/queue":     config.QueueName,
				"reactorcide.io/component": "job",
				// Label for log collector exclusion - users can configure their
				// collectors to exclude pods with this label
				"reactorcide.io/log-exclude": "true",
			},
			Annotations: map[string]string{
				// Annotations to exclude from common log collectors
				// Logs are streamed directly via K8s API for secret masking

				// Fluent Bit exclusion
				"fluentbit.io/exclude": "true",

				// Fluentd exclusion
				"fluentd.kubernetes.io/exclude": "true",

				// Promtail/Loki exclusion
				"promtail.io/ignore": "true",

				// Filebeat exclusion (Elastic)
				"co.elastic.logs/enabled": "false",

				// Vector exclusion
				"vector.dev/exclude": "true",

				// Datadog - disable log collection for this pod
				// Users running Datadog should also configure their agent to
				// respect the reactorcide.io/log-exclude label
				"ad.datadoghq.com/job.logs": `[{"source": "reactorcide", "service": "reactorcide-job"}]`,

				// Store job metadata for reference
				"reactorcide.io/original-job-id": config.JobID,
			},
		},
		Spec: batchv1.JobSpec{
			TTLSecondsAfterFinished: &ttlSeconds,
			ActiveDeadlineSeconds:   activeDeadline, // enforce the configured job timeout at the pod level
			BackoffLimit:            int32Ptr(0),    // No retries - we handle retries at a higher level
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"reactorcide.io/job-id":      config.JobID,
						"reactorcide.io/job-name":    jobName,
						"reactorcide.io/log-exclude": "true",
					},
					Annotations: map[string]string{
						// Same log exclusion annotations on pod template
						"fluentbit.io/exclude":           "true",
						"fluentd.kubernetes.io/exclude":  "true",
						"promtail.io/ignore":             "true",
						"co.elastic.logs/enabled":        "false",
						"vector.dev/exclude":             "true",
						"reactorcide.io/original-job-id": config.JobID,
					},
				},
				Spec: podSpec,
			},
		},
	}

	markKubernetesEgress(job, config)

	logger.WithFields(map[string]interface{}{
		"job_name":  jobName,
		"namespace": kr.namespace,
		"image":     config.Image,
		"command":   LogCommand(config.Command),
	}).Info("Creating Kubernetes Job")

	createdJob, err := kr.clientset.BatchV1().Jobs(kr.namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		if vcsAuthSecretName != "" {
			_ = kr.deleteVCSAuthSecret(context.Background(), vcsAuthSecretName)
		}
		return "", fmt.Errorf("failed to create Kubernetes Job: %w", err)
	}

	logger.WithField("job_name", createdJob.Name).Info("Kubernetes Job created successfully")
	return createdJob.Name, nil
}

// StreamLogs streams stdout and stderr from the job pod
// Logs are streamed directly via K8s API, bypassing any file-based log collectors
func (kr *KubernetesRunner) StreamLogs(ctx context.Context, jobName string) (stdout io.ReadCloser, stderr io.ReadCloser, err error) {
	logger := logging.Log.WithField("job_name", jobName)

	// Wait for pod to be created and get its name
	podName, err := kr.waitForPod(ctx, jobName)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get pod for job: %w", err)
	}

	logger.WithField("pod_name", podName).Info("Streaming logs from pod")

	// Job container logs
	jobStream, err := kr.clientset.CoreV1().Pods(kr.namespace).
		GetLogs(podName, &corev1.PodLogOptions{
			Container:  "job",
			Follow:     true,
			Timestamps: false,
		}).
		Stream(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to stream job logs: %w", err)
	}

	// Builder sidecar logs (if the pod has one). Errors here are non-fatal
	// — we still stream the job.
	var builderStream io.ReadCloser
	if pod, gerr := kr.clientset.CoreV1().Pods(kr.namespace).Get(ctx, podName, metav1.GetOptions{}); gerr == nil {
		for _, ic := range pod.Spec.InitContainers {
			if ic.Name == "builder" {
				bs, berr := kr.clientset.CoreV1().Pods(kr.namespace).
					GetLogs(podName, &corev1.PodLogOptions{
						Container:  "builder",
						Follow:     true,
						Timestamps: false,
					}).
					Stream(ctx)
				if berr != nil {
					logger.WithError(berr).Warn("Failed to open builder sidecar logs")
				} else {
					builderStream = bs
				}
				break
			}
		}
	}

	stdoutReader, stdoutWriter := io.Pipe()
	stderrReader := io.NopCloser(bytes.NewReader(nil))

	// K8s combines stdout/stderr into a single stream per container, so we
	// only tag+merge into stdout. The caller's masker operates on a single
	// stream of lines, which is exactly what we're producing.
	var mu sync.Mutex
	jobTag := &taggingWriter{dest: stdoutWriter, mu: &mu}

	jobDone := make(chan struct{})
	go func() {
		defer close(jobDone)
		defer jobStream.Close()
		if _, cerr := io.Copy(jobTag, jobStream); cerr != nil && cerr != io.EOF {
			logger.WithError(cerr).Error("Error copying pod logs")
		}
		jobTag.Flush()
	}()

	if builderStream != nil {
		builderTag := &taggingWriter{dest: stdoutWriter, mu: &mu, prefix: []byte(BuilderLogPrefix)}
		go func() {
			defer builderStream.Close()
			if _, cerr := io.Copy(builderTag, builderStream); cerr != nil && cerr != io.EOF && cerr != io.ErrClosedPipe {
				logger.WithError(cerr).Warn("Error copying builder sidecar logs")
			}
			builderTag.Flush()
		}()
	}

	// Close the stdout pipe when the job finishes, and close the builder
	// stream so its goroutine can exit (same pattern as DockerRunner).
	go func() {
		<-jobDone
		stdoutWriter.Close()
		if builderStream != nil {
			builderStream.Close()
		}
	}()

	return stdoutReader, stderrReader, nil
}

// jobTerminal reports whether a Job has reached a terminal condition and, if
// so, the exit code (0 for Complete; the pod's exit code for Failed).
func (kr *KubernetesRunner) jobTerminal(ctx context.Context, job *batchv1.Job, jobName string, logger *logrus.Entry) (int, bool) {
	for _, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobComplete && condition.Status == corev1.ConditionTrue {
			logger.Info("Job completed successfully")
			return 0, true
		}
		if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
			exitCode, err := kr.getPodExitCode(ctx, jobName)
			if err != nil {
				logger.WithError(err).Warn("Failed to get pod exit code, returning -1")
				return -1, true
			}
			logger.WithField("exit_code", exitCode).Info("Job failed")
			return exitCode, true
		}
	}
	return 0, false
}

// WaitForCompletion waits for the main job container to exit. The workflow
// output reader stays alive so the worker can copy workflow-output.json from
// the pod-local /job volume before Cleanup removes the pod.
func (kr *KubernetesRunner) WaitForCompletion(ctx context.Context, jobName string) (int, error) {
	logger := logging.Log.WithField("job_name", jobName)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-ticker.C:
		}

		pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
			LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
		})
		if err != nil {
			return -1, fmt.Errorf("failed to list pods for job: %w", err)
		}
		started := false
		for i := range pods.Items {
			pod := &pods.Items[i]
			started = started || mainContainerStarted(pod) || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
			if reason, message := kr.checkPodStartupFailure(ctx, pod); reason != "" {
				return -1, &PodStartupError{Reason: reason, Message: message}
			}
			if code, done := mainContainerExitCode(pod); done {
				if !podHasWorkflowOutputReader(pod) {
					logger.WithField("exit_code", code).Info("Job container completed")
					return code, nil
				}
				ready, readerErr := workflowOutputReaderReady(pod)
				if readerErr != nil {
					return code, readerErr
				}
				if !ready {
					continue
				}
				output, err := kr.readWorkflowOutputFromPod(ctx, pod.Name)
				if err != nil {
					// Keep the real exit code: the main container ran.
					return code, fmt.Errorf("failed to read workflow output: %w", err)
				}
				kr.storeWorkflowOutput(jobName, output)
				logger.WithField("exit_code", code).Info("Job container completed")
				return code, nil
			}
		}

		// A Job can fail before a pod starts, or Stop can delete its pod. Keep
		// the Job condition as a fallback for those paths.
		if job, err := kr.clientset.BatchV1().Jobs(kr.namespace).Get(ctx, jobName, metav1.GetOptions{}); err == nil {
			if jobDeadlineExceeded(job) {
				return -1, errJobDeadlineExceeded()
			}
			if code, done := kr.jobTerminal(ctx, job, jobName, logger); done {
				return code, nil
			}
			if !started && kr.startupExpired(job.CreationTimestamp) {
				var pod *corev1.Pod
				if len(pods.Items) > 0 {
					pod = &pods.Items[0]
				}
				return -1, &PodStartupError{Reason: "StartupTimeout", Message: kr.startupTimeoutMessage(pod)}
			}
		}
	}
}

// ClassifyExit reads the job's pod after a non-zero exit. The kubelet sets
// the main container's termination reason "OOMKilled" when the container
// exceeded its memory limit (oom). A pod that the kubelet evicted (node
// pressure) or that the Job controller failed with no main container exit
// is infra.platform. See ExitClassifier.
func (kr *KubernetesRunner) ClassifyExit(ctx context.Context, jobName string, exitCode int) (string, string) {
	if job, err := kr.clientset.BatchV1().Jobs(kr.namespace).Get(ctx, jobName, metav1.GetOptions{}); err == nil && jobDeadlineExceeded(job) {
		return models.FailureClassTimeout, "DeadlineExceeded"
	}
	pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
	})
	if err != nil {
		return "", ""
	}
	return podExitClass(pods.Items)
}

// kubernetesDeadlineAllowanceSeconds is added to the Job active deadline
// after the job timeout and the startup timeout. It covers the poll interval
// of the worker timeout check and the cancel grace period of the stop.
const kubernetesDeadlineAllowanceSeconds = 300

// jobDeadlineExceeded reports whether the Job controller failed the Job at
// its active deadline.
func jobDeadlineExceeded(job *batchv1.Job) bool {
	for _, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue && condition.Reason == "DeadlineExceeded" {
			return true
		}
	}
	return false
}

func errJobDeadlineExceeded() error {
	return NewFailureError(models.FailureClassTimeout, "DeadlineExceeded", fmt.Errorf("the Kubernetes Job exceeded its active deadline"))
}

// podExitClass is the pure part of ClassifyExit.
func podExitClass(pods []corev1.Pod) (string, string) {
	for i := range pods {
		pod := &pods[i]
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name == "job" && status.State.Terminated != nil && status.State.Terminated.Reason == "OOMKilled" {
				return models.FailureClassOOM, "OOMKilled"
			}
		}
		if pod.Status.Reason == "Evicted" {
			return models.FailureClassPlatform, "Evicted"
		}
	}
	for i := range pods {
		if _, done := mainContainerExitCode(&pods[i]); done {
			return "", ""
		}
	}
	// No pod shows a main container exit: the Job failed around the
	// container (pod deleted, deadline of the Job object).
	return models.FailureClassPlatform, "no main container exit"
}

func mainContainerExitCode(pod *corev1.Pod) (int, bool) {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == "job" && status.State.Terminated != nil {
			return int(status.State.Terminated.ExitCode), true
		}
	}
	return 0, false
}

func podHasWorkflowOutputReader(pod *corev1.Pod) bool {
	for _, container := range pod.Spec.Containers {
		if container.Name == kubernetesWorkflowOutputReader {
			return true
		}
	}
	return false
}

func workflowOutputReaderReady(pod *corev1.Pod) (bool, error) {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != kubernetesWorkflowOutputReader {
			continue
		}
		if status.State.Running != nil {
			return true, nil
		}
		if status.State.Terminated != nil {
			return false, fmt.Errorf("workflow output reader exited before output capture")
		}
		return false, nil
	}
	return false, nil
}

func (kr *KubernetesRunner) readWorkflowOutputFromPod(ctx context.Context, podName string) (string, error) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command := []string{"sh", "-c", "if [ -f /job/workflow-output.json ]; then head -c 1048577 /job/workflow-output.json; fi"}
	if err := kr.executePodCommand(ctx, podName, kubernetesWorkflowOutputReader, command, &stdout, &stderr); err != nil {
		return "", err
	}
	if stdout.Len() > maxKubernetesWorkflowOutput {
		return "", fmt.Errorf("workflow output exceeds %d bytes", maxKubernetesWorkflowOutput)
	}
	return stdout.String(), nil
}

func (kr *KubernetesRunner) executePodCommand(ctx context.Context, podName, containerName string, command []string, stdout, stderr io.Writer) error {
	if kr.execInPod != nil {
		return kr.execInPod(ctx, podName, containerName, command, stdout, stderr)
	}
	if kr.restConfig == nil {
		return fmt.Errorf("Kubernetes REST config is unavailable")
	}
	request := kr.clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(kr.namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: containerName,
			Command:   command,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)
	executor, err := remotecommand.NewSPDYExecutor(kr.restConfig, "POST", request.URL())
	if err != nil {
		return err
	}
	return executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: stdout, Stderr: stderr})
}

func (kr *KubernetesRunner) storeWorkflowOutput(jobName, output string) {
	kr.workflowOutputMu.Lock()
	defer kr.workflowOutputMu.Unlock()
	if kr.workflowOutputs == nil {
		kr.workflowOutputs = make(map[string]string)
	}
	kr.workflowOutputs[jobName] = output
}

// TakeWorkflowOutput returns and removes output captured from the pod-local
// workspace. The bool is true when capture completed, including when the job
// did not create an output file.
func (kr *KubernetesRunner) TakeWorkflowOutput(jobName string) (string, bool) {
	kr.workflowOutputMu.Lock()
	defer kr.workflowOutputMu.Unlock()
	output, ok := kr.workflowOutputs[jobName]
	delete(kr.workflowOutputs, jobName)
	return output, ok
}

// Stop requests a graceful shutdown of the job's pod(s) by deleting them with
// an explicit grace period. Deleting a pod (rather than patching
// terminationGracePeriodSeconds, which is immutable post-creation) is how
// Kubernetes lets a caller override the grace period per-delete:
// DeleteOptions.GracePeriodSeconds controls how long the kubelet waits
// between sending SIGTERM and SIGKILL to the pod's containers, independent
// of the pod spec's default. grace == 0 requests immediate SIGKILL (the
// `kubectl delete --grace-period=0 --force` equivalent).
//
// SpawnJob sets BackoffLimit=0 on the owning Job resource, so when the
// kubelet-terminated pod disappears the Job controller counts it as a
// failure and transitions the Job to JobFailed without creating a
// replacement pod — exactly the condition WaitForCompletion's watch is
// looking for. The pod is deleted (and possibly fully gone) by the time
// WaitForCompletion tries to read its exit code via getPodExitCode, so
// callers should expect -1 rather than a real container exit code for a
// Stop-initiated termination; the caller identifies "this was a stop, not a
// real failure" out-of-band (the cancel-poll result), not from the exit code.
func (kr *KubernetesRunner) Stop(ctx context.Context, jobName string, grace time.Duration) error {
	logger := logging.Log.WithField("job_name", jobName).WithField("grace", grace)
	logger.Info("Stopping Kubernetes job pod(s)")

	pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
	})
	if err != nil {
		return fmt.Errorf("failed to list pods for job: %w", err)
	}
	if len(pods.Items) == 0 {
		// No pod created yet, or already gone — nothing to stop. The normal
		// WaitForCompletion/Cleanup path handles both cases without our help.
		logger.Debug("No pod found for job during Stop")
		return nil
	}

	graceSeconds := int64(grace.Seconds())
	deleteOptions := metav1.DeleteOptions{GracePeriodSeconds: &graceSeconds}

	var lastErr error
	for _, pod := range pods.Items {
		if err := kr.clientset.CoreV1().Pods(kr.namespace).Delete(ctx, pod.Name, deleteOptions); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			logger.WithError(err).WithField("pod_name", pod.Name).Warn("Failed to delete pod during Stop")
			lastErr = err
		}
	}
	return lastErr
}

// Cleanup removes the Kubernetes Job resource
func (kr *KubernetesRunner) Cleanup(ctx context.Context, jobName string) error {
	logger := logging.Log.WithField("job_name", jobName)

	logger.Info("Cleaning up Kubernetes Job")
	defer kr.TakeWorkflowOutput(jobName)

	// Delete the job with propagation policy to delete pods
	propagationPolicy := metav1.DeletePropagationBackground
	deleteOptions := metav1.DeleteOptions{
		PropagationPolicy: &propagationPolicy,
	}

	err := kr.clientset.BatchV1().Jobs(kr.namespace).Delete(ctx, jobName, deleteOptions)
	if err != nil {
		return fmt.Errorf("failed to delete job: %w", err)
	}
	if err := kr.deleteVCSAuthSecret(ctx, jobName+"-vcs-auth"); err != nil {
		logger.WithError(err).Warn("Failed to delete VCS auth secret")
	}

	logger.Info("Kubernetes Job cleaned up successfully")
	return nil
}

func (kr *KubernetesRunner) createVCSAuthSecret(ctx context.Context, secretName string, config *JobConfig) error {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: kr.namespace,
			Labels: map[string]string{
				"reactorcide.io/job-id":    config.JobID,
				"reactorcide.io/component": "vcs-auth",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"gitconfig":   []byte(config.VCSAuth.GitConfig),
			"credentials": []byte(config.VCSAuth.Credentials),
		},
	}
	if _, err := kr.clientset.CoreV1().Secrets(kr.namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("failed to create VCS auth secret: %w", err)
	}
	return nil
}

func (kr *KubernetesRunner) deleteVCSAuthSecret(ctx context.Context, secretName string) error {
	err := kr.clientset.CoreV1().Secrets(kr.namespace).Delete(ctx, secretName, metav1.DeleteOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// validateConfig validates the job configuration
func (kr *KubernetesRunner) validateConfig(config *JobConfig) error {
	if config.Image == "" {
		return fmt.Errorf("container image is required")
	}
	if len(config.Command) == 0 {
		return fmt.Errorf("command is required")
	}
	if config.JobID == "" {
		return fmt.Errorf("job ID is required")
	}
	// Enforce job-level image pull secret rules here, in the worker, before
	// any Kubernetes Job is created. Coordinator-side validation is not
	// load-bearing.
	if err := ValidateImagePullSecretNames(config.ImagePullSecrets); err != nil {
		return err
	}
	if err := EnforceImagePullSecretAllowlist(config.ImagePullSecrets, kr.imagePullSecrets, kr.allowedJobImagePullSecrets); err != nil {
		return err
	}
	return nil
}

// PodStartupError represents a pod that failed to start
type PodStartupError struct {
	Reason  string
	Message string
}

func (e *PodStartupError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("pod failed to start: %s - %s", e.Reason, e.Message)
	}
	return fmt.Sprintf("pod failed to start: %s", e.Reason)
}

// IsPodStartupError checks if an error is a pod startup failure
// Uses errors.As to handle wrapped errors
func IsPodStartupError(err error) bool {
	var podErr *PodStartupError
	return errors.As(err, &podErr)
}

// waitForPod waits for a pod to be created for the job and returns its name
// It also detects pod startup failures (e.g., ImagePullBackOff) and returns early with an error
func (kr *KubernetesRunner) waitForPod(ctx context.Context, jobName string) (string, error) {
	logger := logging.Log.WithField("job_name", jobName)

	// Poll for pod creation
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	timeout := time.NewTimer(kr.podStartupTimeout())
	defer timeout.Stop()

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timeout.C:
			// Before timing out, check if there's a pod with startup failure
			pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
				LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
			})
			if err == nil && len(pods.Items) > 0 {
				if reason, message := kr.checkPodStartupFailure(ctx, &pods.Items[0]); reason != "" {
					return "", &PodStartupError{Reason: reason, Message: message}
				}
				return "", &PodStartupError{Reason: "StartupTimeout", Message: kr.startupTimeoutMessage(&pods.Items[0])}
			}
			return "", &PodStartupError{Reason: "StartupTimeout", Message: kr.startupTimeoutMessage(nil)}
		case <-ticker.C:
			pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
				LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
			})
			if err != nil {
				continue
			}

			if len(pods.Items) > 0 {
				pod := &pods.Items[0]

				// Check for startup failures first (ImagePullBackOff, etc.)
				if reason, message := kr.checkPodStartupFailure(ctx, pod); reason != "" {
					logger.WithFields(map[string]interface{}{
						"pod_name": pod.Name,
						"reason":   reason,
						"message":  message,
					}).Error("Pod startup failure detected")
					return "", &PodStartupError{Reason: reason, Message: message}
				}

				// Wait for the main container. A support sidecar can make the pod
				// Running before the job container starts.
				if mainContainerStarted(pod) || pod.Status.Phase == corev1.PodSucceeded ||
					pod.Status.Phase == corev1.PodFailed {
					return pod.Name, nil
				}
			}
			// A deadline or cancellation can finish the Job before a Pod starts.
			// Use the Job creation time so repeated waits do not reset the limit.
			if job, err := kr.clientset.BatchV1().Jobs(kr.namespace).Get(ctx, jobName, metav1.GetOptions{}); err == nil {
				for _, condition := range job.Status.Conditions {
					if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
						return "", &PodStartupError{Reason: condition.Reason, Message: condition.Message}
					}
				}
				if kr.startupExpired(job.CreationTimestamp) {
					var pod *corev1.Pod
					if len(pods.Items) > 0 {
						pod = &pods.Items[0]
					}
					return "", &PodStartupError{Reason: "StartupTimeout", Message: kr.startupTimeoutMessage(pod)}
				}
			}
		}
	}
}

func mainContainerStarted(pod *corev1.Pod) bool {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == "job" {
			return status.State.Running != nil || status.State.Terminated != nil
		}
	}
	return false
}

// checkPodStartupFailure checks if the pod has a startup failure condition
// Returns the reason and message if a failure is detected, empty strings otherwise
func (kr *KubernetesRunner) checkPodStartupFailure(ctx context.Context, pod *corev1.Pod) (reason, message string) {
	// Check container statuses for waiting states that indicate failures
	for _, status := range pod.Status.ContainerStatuses {
		if status.State.Waiting != nil {
			waiting := status.State.Waiting
			switch waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull", "ImageInspectError", "ErrImageNeverPull":
				// Image-related failures - these won't recover without user intervention
				return waiting.Reason, waiting.Message
			case "CrashLoopBackOff":
				// Container is crashing repeatedly
				return waiting.Reason, waiting.Message
			case "CreateContainerConfigError", "CreateContainerError":
				// Container configuration issues
				return waiting.Reason, waiting.Message
			case "InvalidImageName":
				// Invalid image name
				return waiting.Reason, waiting.Message
			case "RunContainerError":
				// Failed to run the container
				return waiting.Reason, waiting.Message
			}
		}
	}

	// Check init container statuses as well
	for _, status := range pod.Status.InitContainerStatuses {
		if status.State.Waiting != nil {
			waiting := status.State.Waiting
			switch waiting.Reason {
			case "ImagePullBackOff", "ErrImagePull", "ImageInspectError", "ErrImageNeverPull":
				return waiting.Reason, waiting.Message
			case "CrashLoopBackOff":
				return waiting.Reason, waiting.Message
			case "CreateContainerConfigError", "CreateContainerError":
				return waiting.Reason, waiting.Message
			case "InvalidImageName":
				return waiting.Reason, waiting.Message
			case "RunContainerError":
				return waiting.Reason, waiting.Message
			}
		}
	}

	if !mainContainerStarted(pod) && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed {
		if reason, message := kr.checkPodSchedulingFailure(ctx, pod); reason != "" {
			return reason, message
		}
		if kr.startupExpired(pod.CreationTimestamp) {
			return "StartupTimeout", kr.startupTimeoutMessage(pod)
		}
	}

	return "", ""
}

// getPodExitCode gets the exit code from the job's pod
func (kr *KubernetesRunner) getPodExitCode(ctx context.Context, jobName string) (int, error) {
	pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
	})
	if err != nil {
		return -1, err
	}

	if len(pods.Items) == 0 {
		return -1, fmt.Errorf("no pods found for job")
	}

	pod := &pods.Items[0]
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == "job" && status.State.Terminated != nil {
			return int(status.State.Terminated.ExitCode), nil
		}
	}

	return -1, fmt.Errorf("container exit code not available")
}

// IsKubernetesEnvironment checks if the code is running inside a Kubernetes cluster
func IsKubernetesEnvironment() bool {
	// Check for in-cluster service account token
	_, err := os.Stat("/var/run/secrets/kubernetes.io/serviceaccount/token")
	return err == nil
}

// Helper functions for Kubernetes pointer fields.
func int32Ptr(i int32) *int32 {
	return &i
}

func int64Ptr(i int64) *int64 {
	return &i
}

func boolPtr(b bool) *bool {
	return &b
}

// GetJobStatus returns the current status of a Kubernetes job
// Returns: running, succeeded, failed, or pending
// Also returns an error message if the job failed
func (kr *KubernetesRunner) GetJobStatus(ctx context.Context, jobName string) (status string, failureReason string, err error) {
	logger := logging.Log.WithField("job_name", jobName)

	// Get the job
	job, err := kr.clientset.BatchV1().Jobs(kr.namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		return "", "", fmt.Errorf("failed to get job: %w", err)
	}

	// Check job conditions
	for _, condition := range job.Status.Conditions {
		if condition.Type == batchv1.JobComplete && condition.Status == corev1.ConditionTrue {
			return "succeeded", "", nil
		}
		if condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue {
			return "failed", condition.Message, nil
		}
	}

	// Check pod status for more details
	pods, err := kr.clientset.CoreV1().Pods(kr.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("reactorcide.io/job-name=%s", jobName),
	})
	if err != nil {
		logger.WithError(err).Warn("Failed to get pods for job")
		return "pending", "", nil
	}

	if len(pods.Items) == 0 {
		if kr.startupExpired(job.CreationTimestamp) {
			return "failed", "StartupTimeout: " + kr.startupTimeoutMessage(nil), nil
		}
		return "pending", "", nil
	}

	pod := &pods.Items[0]

	// Check for pod startup failures
	if reason, message := kr.checkPodStartupFailure(ctx, pod); reason != "" {
		return "failed", fmt.Sprintf("%s: %s", reason, message), nil
	}
	if !mainContainerStarted(pod) && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed && kr.startupExpired(job.CreationTimestamp) {
		return "failed", "StartupTimeout: " + kr.startupTimeoutMessage(pod), nil
	}

	// Check pod phase
	switch pod.Status.Phase {
	case corev1.PodRunning:
		if !mainContainerStarted(pod) {
			return "pending", "", nil
		}
		return "running", "", nil
	case corev1.PodSucceeded:
		return "succeeded", "", nil
	case corev1.PodFailed:
		// Get failure reason from container status
		for _, status := range pod.Status.ContainerStatuses {
			if status.State.Terminated != nil && status.State.Terminated.ExitCode != 0 {
				return "failed", status.State.Terminated.Reason, nil
			}
		}
		return "failed", "pod failed", nil
	case corev1.PodPending:
		return "pending", "", nil
	default:
		return "pending", "", nil
	}
}

// Ensure KubernetesRunner implements JobRunner interface
var _ JobRunner = (*KubernetesRunner)(nil)
var _ WorkflowOutputReader = (*KubernetesRunner)(nil)
