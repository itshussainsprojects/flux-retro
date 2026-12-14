package main

import (
	"context"
	"sort"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/record"
)

// Spec: CTL-10 — each distinct message is an event of its own, and the same
// message is recorded once. This runs client-go's recorder, the one the
// manager hands out, against a fake API server.
func TestEventsWithTheSameReason(t *testing.T) {
	api := fake.NewSimpleClientset()
	b := record.NewBroadcaster()
	t.Cleanup(b.Shutdown)
	b.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: api.CoreV1().Events("")})
	sink := eventSink{b.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "flux-retro"})}

	d := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "podinfo", UID: "1"},
	}
	const first, second = "cannot reach https://example.com/acme/fleet", "branch \"main\" does not exist in https://example.com/acme/fleet"
	sink.Event(d, true, "GitError", first)
	sink.Event(d, true, "GitError", second)
	sink.Event(d, true, "GitError", second)
	sink.Event(d, false, "Committed", "pushed commit 0a1b2c3d")

	type seen struct {
		kind, reason, message string
		count                 int32
	}
	want := []seen{
		{corev1.EventTypeNormal, "Committed", "pushed commit 0a1b2c3d", 1},
		{corev1.EventTypeWarning, "GitError", second, 2},
		{corev1.EventTypeWarning, "GitError", first, 1},
	}
	var got []seen
	deadline := time.Now().Add(10 * time.Second)
	for {
		list, err := api.CoreV1().Events("default").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got = nil
		for _, e := range list.Items {
			if e.InvolvedObject.Kind != "Deployment" || e.InvolvedObject.Name != "podinfo" {
				t.Fatalf("event about %+v", e.InvolvedObject)
			}
			got = append(got, seen{e.Type, e.Reason, e.Message, e.Count})
		}
		sort.Slice(got, func(i, j int) bool { return got[i].reason+got[i].message < got[j].reason+got[j].message })
		if len(got) == len(want) && got[0] == want[0] && got[1] == want[1] && got[2] == want[2] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("events = %+v\n  want   %+v", got, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
