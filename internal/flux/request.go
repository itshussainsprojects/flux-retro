package flux

import (
	"context"
	"time"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// RequestRun asks image-automation-controller to run an
// ImageUpdateAutomation now, the way RequestReconcile asks for a fetch
// (CTL-18).
func RequestRun(ctx context.Context, c client.Client, automation types.NamespacedName) error {
	var auto autov1.ImageUpdateAutomation
	if err := c.Get(ctx, automation, &auto); err != nil {
		return err
	}
	patch := client.MergeFrom(auto.DeepCopy())
	if auto.Annotations == nil {
		auto.Annotations = map[string]string{}
	}
	auto.Annotations[reconcileRequestAnnotation] = time.Now().Format(time.RFC3339Nano)
	return c.Patch(ctx, &auto, patch)
}
