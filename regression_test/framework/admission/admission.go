// Package admission builds AdmissionReviews for the agent-injector webhook,
// sends them, and reads the answers.
package admission

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"time"

	"github.com/telepresenceio/telepresence/v2/pkg/agentconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/annotation"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
)

// Path is the webhook's injection path.
const Path = "/traffic-agent"

// podUID is the UID of the pods built by this package, one that no pod in the
// cluster has.
const podUID = "00000000-0000-4000-8000-0000000000a0"

// Answer is the part of an AdmissionReview response the tests read.
type Answer struct {
	Allowed bool   `json:"allowed"`
	Patch   []byte `json:"patch"`
}

// Review returns a CREATE AdmissionReview for pod in namespace ns.
func Review(ns string, pod map[string]any) map[string]any {
	return map[string]any{
		"apiVersion": "admission.k8s.io/v1",
		"kind":       "AdmissionReview",
		"request": map[string]any{
			"uid":       "00000000-0000-4000-8000-0000000000a1",
			"kind":      map[string]any{"group": "", "version": "v1", "kind": "Pod"},
			"resource":  map[string]any{"group": "", "version": "v1", "resource": "pods"},
			"namespace": ns,
			"operation": "CREATE",
			"object":    pod,
		},
	}
}

// Pod returns a hand-made pod of the Deployment wl that asks for an agent. It
// carries the workload's selector label and one container named and ported
// like the workload's own, plus the given labels and owner references.
func Pod(wl *rt.Workload, labels map[string]string, owners ...map[string]any) map[string]any {
	lbs := map[string]string{"app": wl.Name}
	maps.Copy(lbs, labels)
	md := map[string]any{
		"name":        "rtest-handmade-pod",
		"namespace":   wl.Namespace,
		"uid":         podUID,
		"labels":      lbs,
		"annotations": map[string]string{annotation.InjectTrafficAgent: "enabled"},
	}
	if len(owners) > 0 {
		md["ownerReferences"] = owners
	}
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata":   md,
		"spec": map[string]any{
			"containers": []any{map[string]any{
				"name":  wl.Name,
				"image": "ghcr.io/telepresenceio/echo-server:0.3.1",
				"ports": []any{map[string]any{"name": "http", "containerPort": wl.Port}},
			}},
		},
	}
}

// WorkloadLabels returns the labels that name the Deployment wl.
func WorkloadLabels(wl *rt.Workload) map[string]string {
	return map[string]string{
		agentconfig.WorkloadNameLabel: wl.Name,
		agentconfig.WorkloadKindLabel: "Deployment",
	}
}

// ControllerOwner returns a controller owner reference to a ReplicaSet.
func ControllerOwner(name, uid string) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "ReplicaSet",
		"name":       name,
		"uid":        uid,
		"controller": true,
	}
}

// LivePodCopy returns a copy of a live pod of workload wl that asks for an
// agent. Its owner references are the live pod's.
func LivePodCopy(ctx context.Context, r *rt.Runtime, wl *rt.Workload) (map[string]any, error) {
	var pl struct {
		Items []map[string]any `json:"items"`
	}
	if err := r.KubectlJSON(ctx, wl.Namespace, &pl, "get", "pod", "-l", "app="+wl.Name); err != nil {
		return nil, err
	}
	if len(pl.Items) == 0 {
		return nil, fmt.Errorf("%s.%s has no pods", wl.Name, wl.Namespace)
	}
	pod := pl.Items[0]
	delete(pod, "status")
	md, ok := pod["metadata"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("pod of %s.%s has no metadata", wl.Name, wl.Namespace)
	}
	for _, k := range []string{"resourceVersion", "creationTimestamp", "managedFields"} {
		delete(md, k)
	}
	md["name"] = "rtest-copied-pod"
	md["uid"] = podUID
	anns, _ := md["annotations"].(map[string]any)
	if anns == nil {
		anns = map[string]any{}
	}
	anns[annotation.InjectTrafficAgent] = "enabled"
	md["annotations"] = anns
	return pod, nil
}

// ReplicaSetName returns the name of the ReplicaSet that owns a live pod of
// workload wl.
func ReplicaSetName(ctx context.Context, r *rt.Runtime, wl *rt.Workload) (string, error) {
	var pl struct {
		Items []struct {
			Metadata struct {
				OwnerReferences []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := r.KubectlJSON(ctx, wl.Namespace, &pl, "get", "pod", "-l", "app="+wl.Name); err != nil {
		return "", err
	}
	for _, pod := range pl.Items {
		for _, o := range pod.Metadata.OwnerReferences {
			if o.Kind == "ReplicaSet" {
				return o.Name, nil
			}
		}
	}
	return "", fmt.Errorf("%s.%s has no pod owned by a ReplicaSet", wl.Name, wl.Namespace)
}

// Do sends one request to the webhook port at hostPort and returns the status
// code and body.
func Do(ctx context.Context, hostPort, method, path string, header map[string]string, body []byte) (int, []byte, error) {
	cl := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the webhook's certificate is self-signed
			DisableKeepAlives: true,
		},
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+hostPort+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rsp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer rsp.Body.Close()
	b, err := io.ReadAll(rsp.Body)
	return rsp.StatusCode, b, err
}

// Send posts review to the webhook at hostPort. It returns the status code,
// the raw body and, for a 200, the decoded answer.
func Send(ctx context.Context, hostPort string, review map[string]any) (code int, body []byte, answer Answer, err error) {
	data, err := json.Marshal(review)
	if err != nil {
		return 0, nil, answer, err
	}
	code, body, err = Do(ctx, hostPort, http.MethodPost, Path, map[string]string{"Content-Type": "application/json"}, data)
	if err != nil || code != http.StatusOK {
		return code, body, answer, err
	}
	var decision struct {
		Response Answer `json:"response"`
	}
	err = json.Unmarshal(body, &decision)
	return code, body, decision.Response, err
}
