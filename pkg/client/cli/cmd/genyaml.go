package cmd

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	apps "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	argorollouts "github.com/datawire/argo-rollouts-go-client/pkg/client/clientset/versioned"
	"github.com/telepresenceio/telepresence/v2/pkg/agentconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/agentmap"
	"github.com/telepresenceio/telepresence/v2/pkg/annotation"
	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/client/cli/flags"
	"github.com/telepresenceio/telepresence/v2/pkg/errcat"
	"github.com/telepresenceio/telepresence/v2/pkg/json"
	"github.com/telepresenceio/telepresence/v2/pkg/k8sapi"
)

type genYAMLCommand struct {
	outputFile   string
	inputFile    string
	configFile   string
	workloadName string
	namespace    string
}

func genYAML() *cobra.Command {
	info := genYAMLCommand{}
	cmd := &cobra.Command{
		Use:  "genyaml",
		Args: cobra.NoArgs,

		Short: "Generate YAML for use in kubernetes manifests.",
		Long: `Generate traffic-agent yaml for use in kubernetes manifests.
This allows the traffic agent to be injected by hand into existing kubernetes manifests.
For your modified workload to be valid, you'll have to manually inject annotations, a
container, and a volume into the workload; you can do this by running "genyaml config",
"genyaml container", "genyaml initcontainer", "genyaml annotations", and "genyaml volume".

NOTE: It is recommended that you not do this unless strictly necessary. Instead, we suggest letting
telepresence's webhook injector configure the traffic agents on demand.`,
		ValidArgsFunction: cobra.NoFileCompletions,
	}
	fs := cmd.PersistentFlags()
	fs.StringVarP(&info.outputFile, "output", "o", "-",
		"Path to the file to place the output in. Defaults to '-' which means stdout.")
	cmd.AddCommand(
		genConfigMapSubCommand(&info),
		genContainerSubCommand(&info),
		genInitContainerSubCommand(&info),
		genVAnnotationsSubCommand(&info),
		genVolumeSubCommand(&info),
	)
	return cmd
}

func getInput(inputFile string) ([]byte, error) {
	var f io.ReadCloser
	if inputFile == "-" {
		f = os.Stdin
	} else {
		var err error
		if f, err = os.Open(inputFile); err != nil {
			return nil, errcat.User.Errorf(err, "unable to open input file %q", inputFile)
		}
		defer f.Close()
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, errcat.User.Errorf(err, "error reading from %s", inputFile)
	}
	return b, nil
}

func (i *genYAMLCommand) getOutputWriter() (io.WriteCloser, error) {
	if i.outputFile == "-" {
		return os.Stdout, nil
	}
	f, err := os.Create(i.outputFile)
	if err != nil {
		return nil, errcat.User.Errorf(err, "unable to open output file %s", i.outputFile)
	}
	return f, nil
}

func (i *genYAMLCommand) loadConfigMapEntry() (*agentconfig.Sidecar, error) {
	if i.configFile == "" {
		return nil, errcat.User.New("--agent <agent config> must be provided")
	}
	b, err := getInput(i.configFile)
	if err != nil {
		return nil, err
	}
	var cfg agentconfig.Sidecar
	b, err = yaml.YAMLToJSON(b)
	if err == nil {
		err = json.Unmarshal(b, &cfg, false)
	}
	if err != nil {
		return nil, errcat.User.Newf("unable to parse config %s: %w", i.configFile, err)
	}
	return &cfg, nil
}

func (i *genYAMLCommand) loadWorkload(ctx context.Context) (k8sapi.Workload, error) {
	if i.inputFile == "" {
		if i.workloadName == "" {
			return nil, errcat.User.New("either --input or --workload must be provided")
		}
		return k8sapi.GetWorkload(ctx, i.workloadName, i.namespace, "")
	}
	b, err := getInput(i.inputFile)
	if err != nil {
		return nil, err
	}

	scheme := runtime.NewScheme()
	scheme.AddKnownTypes(schema.GroupVersion{Group: apps.GroupName, Version: "v1"}, &apps.StatefulSet{}, &apps.Deployment{}, &apps.ReplicaSet{})
	codecFactory := serializer.NewCodecFactory(scheme)
	deserializer := codecFactory.UniversalDeserializer()

	obj, kind, err := deserializer.Decode(b, nil, nil)
	if err != nil {
		return nil, errcat.User.Newf("unable to parse yaml in %s: %w", i.inputFile, err)
	}
	wl, err := k8sapi.WrapWorkload(obj)
	if err != nil {
		return nil, errcat.User.Newf("unexpected object of kind %s; please pass in a Deployment, ReplicaSet, or StatefulSet", kind)
	}
	if wl.GetNamespace() == "" {
		if d, ok := k8sapi.DeploymentImpl(wl); ok {
			d.Namespace = i.namespace
		} else if r, ok := k8sapi.ReplicaSetImpl(wl); ok {
			r.Namespace = i.namespace
		} else if s, ok := k8sapi.StatefulSetImpl(wl); ok {
			s.Namespace = i.namespace
		}
	}
	return wl, nil
}

func (i *genYAMLCommand) writeObjToOutput(obj any) error {
	doc, err := json.Marshal(obj)
	if err == nil {
		doc, err = yaml.JSONToYAML(doc)
	}
	if err != nil {
		return errcat.User.Errorf(err, "unable to marshal agent container")
	}
	w, err := i.getOutputWriter()
	if err != nil {
		return err
	}
	defer w.Close()
	_, err = w.Write(doc)
	if err != nil {
		return errcat.User.Errorf(err, "unable to write to output %s", i.outputFile)
	}
	return nil
}

func (i *genYAMLCommand) WithJoinedClientSetInterface(ctx context.Context, flagMap map[string]string) (context.Context, error) {
	configFlags := genericclioptions.NewConfigFlags(false)
	fs := pflag.NewFlagSet("", 0)
	configFlags.AddFlags(fs)
	for k, v := range flagMap {
		if err := fs.Set(k, v); err != nil {
			return nil, errcat.User.Errorf(err, "error processing kubectl flag --%s=%s", k, v)
		}
	}

	configLoader := configFlags.ToRawKubeConfigLoader()
	restConfig, err := configLoader.ClientConfig()
	if err != nil {
		return nil, errcat.Config.New(err)
	}

	config, err := configLoader.RawConfig()
	if err != nil {
		return nil, errcat.Config.New(err)
	}
	if len(config.Contexts) == 0 {
		return nil, errcat.Config.New("kubeconfig has no context definition")
	}

	ctxName := flagMap["context"]
	if ctxName == "" {
		ctxName = config.CurrentContext
	}
	c, ok := config.Contexts[ctxName]
	if !ok {
		return nil, errcat.Config.Newf("context %q does not exist in the kubeconfig", ctxName)
	}
	i.namespace = flagMap["namespace"]
	if i.namespace == "" {
		i.namespace = c.Namespace
		if i.namespace == "" {
			i.namespace = "default"
		}
	}
	cs, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return ctx, err
	}
	if acs, err := argorollouts.NewForConfig(restConfig); err == nil {
		return k8sapi.WithJoinedClientSetInterface(ctx, cs, acs), nil
	}
	return ctx, err
}

type genConfigMap struct {
	agentmap.GeneratorConfig
	*genYAMLCommand
}

func allKubeFlags() *pflag.FlagSet {
	kubeFlags := pflag.NewFlagSet("Kubernetes flags", 0)
	kubeConfig := genericclioptions.NewConfigFlags(false)
	kubeConfig.AddFlags(kubeFlags)
	return kubeFlags
}

func genConfigMapSubCommand(yamlInfo *genYAMLCommand) *cobra.Command {
	kubeFlags := allKubeFlags()
	info := genConfigMap{genYAMLCommand: yamlInfo}
	cmd := &cobra.Command{
		Use:   "config",
		Args:  cobra.NoArgs,
		Short: "Generate YAML for the agent's entry in the telepresence-agents configmap.",
		Long:  "Generate YAML for the agent's entry in the telepresence-agents configmap. See genyaml for more info on what this means",
		RunE: func(cmd *cobra.Command, args []string) error {
			return info.run(cmd, flags.Map(kubeFlags))
		},
	}

	fs := cmd.Flags()
	fs.StringVarP(&info.inputFile, "input", "i", "",
		"Path to the yaml containing the workload definition (i.e. Deployment, StatefulSet, etc). Pass '-' for stdin.. Mutually exclusive to --workload")
	fs.StringVarP(&info.workloadName, "workload", "w", "",
		"Name of the workload. If given, the workload will be retrieved from the cluster, mutually exclusive to --input")
	fs.Uint16Var(&info.AgentPort, "agent-port", 9900,
		"The port number you wish the agent to listen on.")
	fs.StringVar(&info.QualifiedAgentImage, "agent-image", "ghcr.io/telepresenceio/tel2:<current version>",
		`The qualified name of the agent image`)
	fs.Uint16Var(&info.ManagerPort, "manager-port", 8081,
		`The traffic-manager API port`)
	fs.StringVar(&info.ManagerNamespace, "manager-namespace", "ambassador",
		`The traffic-manager namespace`)
	fs.TextVar(&info.LogLevel, "loglevel", slog.LevelInfo,
		"The log `level` for the generated traffic-agent sidecar")
	fs.AddFlagSet(kubeFlags)
	return cmd
}

func (g *genConfigMap) generateConfigMap(ctx context.Context, wl k8sapi.Workload) (*agentconfig.Sidecar, error) {
	g.WatchRetryInterval = 10 * time.Second
	ac, err := g.Generate(ctx, wl, nil)
	if err != nil {
		return nil, errcat.NoDaemonLogs.New(err)
	}
	return ac, nil
}

func (g *genConfigMap) run(cmd *cobra.Command, kubeFlags map[string]string) error {
	// Resolve the placeholder in the default agent image with the actual version.
	g.QualifiedAgentImage = strings.ReplaceAll(g.QualifiedAgentImage, "<current version>", client.Semver().FinalizeVersion())
	ctx, err := g.WithJoinedClientSetInterface(cmd.Context(), kubeFlags)
	if err != nil {
		return err
	}

	wl, err := g.loadWorkload(ctx)
	if err != nil {
		return err
	}

	cfg, err := g.generateConfigMap(ctx, wl)
	if err != nil {
		return err
	}
	cfg.Manual = true
	return g.writeObjToOutput(cfg)
}

type genContainerInfo struct {
	*genYAMLCommand
}

func genContainerSubCommand(yamlInfo *genYAMLCommand) *cobra.Command {
	kubeFlags := allKubeFlags()
	info := genContainerInfo{genYAMLCommand: yamlInfo}
	cmd := &cobra.Command{
		Use:   "container",
		Args:  cobra.NoArgs,
		Short: "Generate YAML for the traffic-agent container.",
		Long:  "Generate YAML for the traffic-agent container. See genyaml for more info on what this means",
		RunE: func(cmd *cobra.Command, args []string) error {
			return info.run(cmd, flags.Map(kubeFlags))
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&info.inputFile, "input", "i", "",
		"Optional path to the yaml containing the workload definition (i.e. Deployment, StatefulSet, etc). Pass '-' for stdin. Loaded from cluster by default")
	fs.StringVarP(&info.configFile, "agent", "a", "", "Path to the yaml containing the generated agent config")
	fs.AddFlagSet(kubeFlags)
	return cmd
}

func (g *genContainerInfo) run(cmd *cobra.Command, kubeFlags map[string]string) error {
	ctx, err := g.WithJoinedClientSetInterface(cmd.Context(), kubeFlags)
	if err != nil {
		return err
	}

	cm, err := g.loadConfigMapEntry()
	if err != nil {
		return err
	}
	if g.inputFile == "" {
		g.workloadName = cm.WorkloadName
	}

	wl, err := g.loadWorkload(ctx)
	if err != nil {
		return err
	}

	// Sanity check
	if wl.GetName() != cm.WorkloadName {
		return errcat.User.Newf("name %q of loaded workload is different from %q loaded configmap entry", wl.GetName(), cm.WorkloadName)
	}
	if wl.GetKind() != cm.WorkloadKind {
		return errcat.User.Newf("kind %q of loaded workload is different from %q loaded configmap entry", wl.GetKind(), cm.WorkloadKind)
	}

	ab := agentconfig.ContainerBuilder{
		Pod:    wl.GetPodTemplate(),
		Config: cm,
	}
	agentContainer, _, err := ab.AgentContainer(ctx)
	if err != nil {
		return errcat.User.New(err)
	}
	return g.writeObjToOutput(agentContainer)
}

type genInitContainerInfo struct {
	*genYAMLCommand
}

func genInitContainerSubCommand(yamlInfo *genYAMLCommand) *cobra.Command {
	kubeFlags := allKubeFlags()
	info := genInitContainerInfo{genYAMLCommand: yamlInfo}
	cmd := &cobra.Command{
		Use:   "initcontainer",
		Args:  cobra.NoArgs,
		Short: "Generate YAML for the traffic-agent init container.",
		Long:  "Generate YAML for the traffic-agent init container. See genyaml for more info on what this means",
		RunE: func(cmd *cobra.Command, args []string) error {
			return info.run(cmd, flags.Map(kubeFlags))
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&info.configFile, "agent", "a", "", "Path to the yaml containing the generated agent config")
	fs.AddFlagSet(kubeFlags)
	return cmd
}

func (g *genInitContainerInfo) run(*cobra.Command, map[string]string) error {
	cm, err := g.loadConfigMapEntry()
	if err != nil {
		return err
	}

	for _, cc := range cm.Containers {
		for _, ic := range cc.Intercepts {
			if ic.Headless || ic.TargetPortNumeric {
				return g.writeObjToOutput(agentconfig.InitContainer(cm, cm.SecurityContext, ""))
			}
		}
	}
	return errcat.User.New("deployment does not need an init container")
}

type genAnnotationsInfo struct {
	*genYAMLCommand
}

func genVAnnotationsSubCommand(yamlInfo *genYAMLCommand) *cobra.Command {
	info := genAnnotationsInfo{genYAMLCommand: yamlInfo}
	cmd := &cobra.Command{
		Use:   "annotations",
		Args:  cobra.NoArgs,
		Short: "Generate YAML for the pod template metadata annotations.",
		Long:  "Generate YAML for the pod template metadata annotations. See genyaml for more info on what this means",
		RunE: func(*cobra.Command, []string) error {
			return info.run()
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&info.configFile, "agent", "a", "", "Path to the yaml containing the generated agent config")
	return cmd
}

func (g *genAnnotationsInfo) run() error {
	cm, err := g.loadConfigMapEntry()
	if err != nil {
		return err
	}
	cmJSON, err := agentconfig.MarshalTight(cm)
	if err != nil {
		return err
	}
	anns := map[string]string{
		annotation.InjectTrafficAgent: "enabled",
		annotation.ManuallyInjected:   "true",
		annotation.Config:             cmJSON,
	}
	return g.writeObjToOutput(anns)
}

type genVolumeInfo struct {
	*genYAMLCommand
}

func genVolumeSubCommand(yamlInfo *genYAMLCommand) *cobra.Command {
	info := genVolumeInfo{genYAMLCommand: yamlInfo}
	kubeFlags := allKubeFlags()
	cmd := &cobra.Command{
		Use:   "volume",
		Args:  cobra.NoArgs,
		Short: "Generate YAML for the traffic-agent volume.",
		Long:  "Generate YAML for the traffic-agent volume. See genyaml for more info on what this means",
		RunE: func(cmd *cobra.Command, args []string) error {
			return info.run()
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&info.inputFile, "input", "i", "",
		"Optional path to the yaml containing the workload definition (i.e. Deployment, StatefulSet, etc). Pass '-' for stdin. Loaded from cluster by default")
	fs.StringVarP(&info.configFile, "agent", "a", "", "Path to the yaml containing the generated agent config")
	fs.AddFlagSet(kubeFlags)
	return cmd
}

func (g *genVolumeInfo) run() error {
	volumes, err := agentconfig.AgentVolumes(g.workloadName, nil, "")
	if err != nil {
		return err
	}
	return g.writeObjToOutput(&volumes)
}
