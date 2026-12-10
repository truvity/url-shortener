package admission

import (
	"context"
	"fmt"
	"log/slog"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"

	"github.com/truvity/atoom/common/call"
	"github.com/truvity/atoom/socket"
	atoomdynamodb "github.com/truvity/atoom/store/dynamodb"
	"github.com/truvity/atoom/store/gen/atoom/store/v1alpha1/storev1alpha1connect"

	"github.com/truvity/quota/atoomstore"
)

// DynamoDB is where the counters are.
type DynamoDB struct {
	// Table is this project's counter table. The deployment makes it; this
	// binary never makes, describes or changes one.
	Table string
	// Region is the table's region.
	Region string
}

// OpenDynamoDB returns the Admission over the project's table: atoom's DynamoDB
// driver linked into this process (no sidecar, no socket), quota's adapter over
// the driver's item port, and the block over the adapter.
//
// The AWS credentials are the SDK's default chain, and in a pod that is EKS Pod
// Identity: the container credentials endpoint the agent injects, for the role
// that is bound to this component's ServiceAccount. Nothing is configured here
// and no secret is read. That role holds GetItem, BatchGetItem, UpdateItem,
// PutItem and DeleteItem on the one table, which is exactly what the driver's
// Add and quota's limit items do; so this does not call DescribeTable
// (CheckTable) or make a table (EnsureTable): the role has no such action, and
// the call would only fail the start.
//
// Nothing here reaches AWS before the first Admit. A table that is missing or
// a role that is too narrow therefore shows at the first admission, as an
// unavailable decision (the meter fails closed), not as a start that fails.
func OpenDynamoDB(ctx context.Context, log *slog.Logger, d DynamoDB, opts Options) (*Admission, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(d.Region))
	if err != nil {
		return nil, fmt.Errorf("load the AWS configuration: %w", err)
	}
	svc, err := atoomdynamodb.New(atoomdynamodb.Options{
		DynamoDB: awsdynamodb.NewFromConfig(awsCfg),
		Table:    d.Table,
		Logger:   log,
	})
	if err != nil {
		return nil, fmt.Errorf("the DynamoDB item driver: %w", err)
	}
	hc, stopStore := socket.InProcess(svc.Handler())
	client := storev1alpha1connect.NewItemServiceClient(hc, "http://store", call.ClientOptions()...)

	counter, err := atoomstore.New(client)
	if err != nil {
		stopStore()
		return nil, err
	}
	// Capabilities is answered by the driver itself, without a call to AWS:
	// this holds the driver to what quota needs (counters, with their
	// idempotency key) at start.
	if err := counter.Check(ctx); err != nil {
		stopStore()
		return nil, err
	}

	a, err := New(counter, opts)
	if err != nil {
		stopStore()
		return nil, err
	}
	closeBlock := a.stop
	a.stop = func() {
		closeBlock()
		stopStore()
	}
	return a, nil
}
