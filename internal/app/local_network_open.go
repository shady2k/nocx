package app

import (
	"context"
	"encoding/json"
	"errors"

	helperclient "github.com/shady2k/nocx/internal/helper/client"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/transport"
)

func isLocalNetworkDialRefusal(err error) bool {
	var refusal *helperclient.RefusalError
	if !errors.As(err, &refusal) || refusal.Code != string(proto.ProbeUnreachable) {
		return false
	}
	var details proto.SSHUnreachableDetails
	return json.Unmarshal(refusal.Details, &details) == nil && details.DirectLocalNetwork
}

func localNetworkOpenRefusal(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return transport.RefuseLocalNetworkUnreachable()
}
