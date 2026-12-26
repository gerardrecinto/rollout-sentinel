package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/gerardrecinto/rollout-sentinel/pkg/analyzer"
	"github.com/gerardrecinto/rollout-sentinel/pkg/client"
	"github.com/gerardrecinto/rollout-sentinel/pkg/config"
	"github.com/gerardrecinto/rollout-sentinel/pkg/notify"
	"github.com/gerardrecinto/rollout-sentinel/pkg/triage"
)

var Version = "v1.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	command := os.Args[1]

	switch command {
	case "version":
		fmt.Printf("rollout-sentinel %s (%s/%s, %s)\n", Version, runtime.GOOS, runtime.GOARCH, runtime.Version())

	case "check":
		runCheck(os.Args[2:])

	case "monitor":
		runMonitor(os.Args[2:])

	case "triage":
		runTriage(os.Args[2:])

	case "help", "-h", "--help":
		printUsage()

	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", command)
		printUsage()
		os.Exit(1)
	}
}

func requireDemo(enabled bool) {
	if !enabled {
		fmt.Fprintln(os.Stderr, "This command has no live backend. Pass --demo to use synthetic metrics and mock actions; do not use it as a production rollout gate.")
		os.Exit(2)
	}
	fmt.Fprintln(os.Stderr, "Simulation only: synthetic metrics, mock cluster actions, and canned incident synthesis. No live system is contacted.")
}

func printUsage() {
	fmt.Println("rollout-sentinel - canary evaluation and triage simulator")
	fmt.Println("Simulation only: no live Kubernetes, Prometheus, or model adapter is connected.")
	fmt.Println("\nUsage:")
	fmt.Println("  rollout-sentinel <command> [flags]")
	fmt.Println("\nAvailable Commands:")
	fmt.Println("  check     Evaluate current canary deployment SLO gates (one-shot)")
	fmt.Println("  monitor   Continuous progressive canary weight progression & gate verification")
	fmt.Println("  triage    Run rule-based and AI-assisted root-cause diagnosis on unhealthy pods")
	fmt.Println("  version   Print rollout-sentinel version")
}

func runCheck(args []string) {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	demo := fs.Bool("demo", false, "Explicitly run synthetic metrics and mock Kubernetes actions")
	service := fs.String("service", "retail-checkout-api", "Target Kubernetes service name")
	namespace := fs.String("namespace", "production", "Target Kubernetes namespace")
	weight := fs.Int("weight", 10, "Current canary traffic weight percent")
	jsonOutput := fs.Bool("json", false, "Output results in JSON format")
	natsURL := fs.String("nats-url", "", "NATS server URL to publish step/rollback events to (disabled if empty)")
	_ = fs.Parse(args)
	requireDemo(*demo)

	cfg := config.DefaultConfig()
	cfg.ServiceName = *service
	cfg.Namespace = *namespace

	k8sMock := &client.MockK8sClient{}
	metricsMock := &client.MockMetricsProvider{}
	llmMock := &triage.MockLLMClient{}

	ctrl := analyzer.NewController(cfg, k8sMock, metricsMock, llmMock)
	publisher, closePublisher := setupPublisher(*natsURL)
	defer closePublisher()
	ctrl.SetPublisher(publisher)

	res, err := ctrl.RunStepAnalysis(context.Background(), *weight)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error during evaluation: %v\n", err)
		os.Exit(1)
	}

	if *jsonOutput {
		data, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(data))
		return
	}

	printReport(res)
}

func runMonitor(args []string) {
	fs := flag.NewFlagSet("monitor", flag.ExitOnError)
	demo := fs.Bool("demo", false, "Explicitly run the simulated monitoring loop")
	service := fs.String("service", "retail-checkout-api", "Target Kubernetes service name")
	namespace := fs.String("namespace", "production", "Target Kubernetes namespace")
	maxSteps := fs.Int("steps", 3, "Maximum canary progression steps to simulate")
	natsURL := fs.String("nats-url", "", "NATS server URL to publish step/rollback events to (disabled if empty)")
	_ = fs.Parse(args)
	requireDemo(*demo)

	cfg := config.DefaultConfig()
	cfg.ServiceName = *service
	cfg.Namespace = *namespace

	k8sMock := &client.MockK8sClient{}
	metricsMock := &client.MockMetricsProvider{}
	llmMock := &triage.MockLLMClient{}

	ctrl := analyzer.NewController(cfg, k8sMock, metricsMock, llmMock)
	publisher, closePublisher := setupPublisher(*natsURL)
	defer closePublisher()
	ctrl.SetPublisher(publisher)

	currentWeight := 10
	for step := 1; step <= *maxSteps; step++ {
		fmt.Printf("\n--- [STEP %d/%d] Evaluating canary at %d%% traffic weight ---\n", step, *maxSteps, currentWeight)
		res, err := ctrl.RunStepAnalysis(context.Background(), currentWeight)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Step failure: %v\n", err)
			os.Exit(1)
		}
		printReport(res)

		if res.RollbackTriggered {
			fmt.Println("\n[ABORT] Automated rollback was triggered. Halting progressive deployment loop.")
			break
		}

		currentWeight += cfg.StepWeightPercent
		if currentWeight >= 100 {
			fmt.Println("\n[SUCCESS] Canary achieved 100% traffic weight with all SLO quality gates satisfied.")
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// setupPublisher connects to NATS when natsURL is non-empty and returns the
// resulting publisher plus a cleanup func to defer. When natsURL is empty
// (the default) it returns notify.NoopPublisher and a no-op cleanup, so the
// CLI's behavior is unchanged unless -nats-url is explicitly passed.
func setupPublisher(natsURL string) (notify.EventPublisher, func()) {
	if natsURL == "" {
		return notify.NoopPublisher{}, func() {}
	}
	pub, err := notify.NewNATSPublisher(natsURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error connecting to NATS at %s: %v\n", natsURL, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "[notify] publishing step/rollback events to %s\n", natsURL)
	return pub, func() {
		if closeErr := pub.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "warning: failed closing NATS connection: %v\n", closeErr)
		}
	}
}

func runTriage(args []string) {
	fs := flag.NewFlagSet("triage", flag.ExitOnError)
	demo := fs.Bool("demo", false, "Explicitly use sample pod logs and canned triage")
	podName := fs.String("pod", "retail-checkout-api-canary-7f8d-x9", "Pod name to diagnose")
	reason := fs.String("reason", "OOMKilled", "Reported pod failure reason")
	exitCode := fs.Int("exit-code", 137, "Pod exit code")
	_ = fs.Parse(args)
	requireDemo(*demo)

	pod := client.PodInfo{
		Name:         *podName,
		Namespace:    "production",
		Phase:        "Failed",
		ExitCode:     *exitCode,
		Reason:       *reason,
		RecentLogs:   []string{"2026-08-27T07:22:10Z [ERROR] Heap allocation failed (512MB limit exceeded)"},
		Events:       []string{"Killing container with id containerd://retail-api: cgroup memory limit exceeded"},
		RestartCount: 3,
	}

	fmt.Println("================================================================================")
	fmt.Println("                  ROLLOUT-SENTINEL: POD FAILURE TRIAGE ENGINE                   ")
	fmt.Println("================================================================================")
	fmt.Printf("Target Pod:      %s\n", pod.Name)
	fmt.Printf("Failure Reason:  %s (Exit Code: %d)\n\n", pod.Reason, pod.ExitCode)

	res := triage.ClassifyPodFailure(pod)
	fmt.Printf("[1] DETERMINISTIC RULE CLASSIFIER:\n")
	fmt.Printf("    Category:       %s\n", res.Category)
	fmt.Printf("    Confidence:     %.1f%%\n", res.ConfidenceScore*100)
	fmt.Printf("    Root Cause:     %s\n", res.RootCauseSummary)
	fmt.Printf("    Remediation:    %s\n\n", res.SuggestedRemediation)

	llmMock := &triage.MockLLMClient{}
	llmResp, _ := llmMock.AnalyzeIncident(context.Background(), triage.LLMTriageRequest{
		ServiceName:     "retail-checkout-api",
		Namespace:       "production",
		CanaryVersion:   "v2.14.0",
		BaselineVersion: "v2.13.9",
		UnhealthyPods:   []client.PodInfo{pod},
	})

	if llmResp != nil {
		fmt.Printf("[2] AI / LLM ROOT-CAUSE SYNTHESIS:\n")
		fmt.Printf("    Title:          %s\n", llmResp.IncidentTitle)
		fmt.Printf("    Summary:        %s\n", llmResp.ExecutiveSummary)
		fmt.Printf("    Hypothesis:     %s\n", llmResp.RootCauseHypothesis)
		fmt.Printf("    Rollback Recom: %v\n", llmResp.RollbackRecommended)
		fmt.Println("    Immediate Actions:")
		for _, a := range llmResp.ImmediateActions {
			fmt.Printf("      - %s\n", a)
		}
	}
	fmt.Println("================================================================================")
}

func printReport(res *analyzer.AnalysisResult) {
	fmt.Printf("Status Verdict:  [%s]\n", res.Evaluation.Verdict)
	fmt.Printf("Action:          %s\n", res.ActionTaken)
	fmt.Printf("Summary:         %s\n", res.Evaluation.Summary)
	fmt.Printf("Quality Gates (%d evaluated):\n", len(res.Evaluation.GateResults))
	for _, g := range res.Evaluation.GateResults {
		status := "PASS"
		if !g.Passed {
			status = "FAIL"
		}
		fmt.Printf("  [%s] %-28s -> %s\n", status, g.GateName, g.Details)
	}
}
