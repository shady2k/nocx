package app

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/shady2k/nocx/internal/connection"
	"github.com/shady2k/nocx/internal/helper/proto"
	"github.com/shady2k/nocx/internal/transport"
)

func prepareSSHOpen(resolver *connection.Resolver) func(context.Context, transport.OpenSpec) (transport.SSHOpenPlan, error) {
	return func(ctx context.Context, spec transport.OpenSpec) (transport.SSHOpenPlan, error) {
		req := connection.Request{ProfileID: spec.ProfileID, OpenPlain: spec.OpenPlain, Restore: spec.Restore}
		if route := spec.StoredRoute; route != nil && route.ProfileID != "" {
			// A cold restore can arrive with an address because the deleted
			// profile is already absent from the renderer's catalog.
			if req.Restore && req.ProfileID == "" {
				req.ProfileID = route.ProfileID
			}
			if req.ProfileID == route.ProfileID {
				req.StoredRoute = &connection.StoredRoute{
					Destination:   connection.Destination{Host: route.Host, User: route.User, Port: route.Port},
					EffectiveHost: route.EffectiveHost,
				}
			}
		}
		if spec.TypedOptions != nil {
			req = connection.Request{
				Typed: &connection.TypedPlan{
					Destination: connection.Destination{Host: spec.Host, User: spec.User, Port: spec.Port},
					Options:     spec.TypedOptions,
				},
				OpenPlain: spec.OpenPlain,
			}
		} else if req.ProfileID == "" {
			req.Destination = &connection.Destination{Host: spec.Host, User: spec.User, Port: spec.Port}
		}
		answer, err := resolver.ResolveConnection(ctx, req)
		if err != nil {
			return transport.SSHOpenPlan{}, err
		}
		if answer.Plain != nil && spec.OpenPlain && spec.FailedCause == "host-key-changed" {
			target := spec.PreviousTarget
			hc := answer.HostConfig
			// Nocx stores routed keys under an opaque route identity. Only a
			// direct launch that will consult the same store and host identity
			// can carry forward this particular refusal.
			if target == nil || len(target.Route) != 0 || len(answer.Plain.Jumps) != 0 ||
				hc == nil || hc.ProxyJump != "" || hc.ProxyCommand != "" || hc.HostKeyAlias != "" ||
				!hc.ChecksDefaultKnownHosts() || hc.User == "" || hc.Port == 0 ||
				!strings.EqualFold(target.KnownHostsAddr, net.JoinHostPort(hc.HostName, strconv.Itoa(hc.Port))) ||
				target.User != hc.User {
				return transport.SSHOpenPlan{}, errors.New("system SSH cannot verify this route against the same known_hosts entry; correct the host key in nocx before retrying")
			}
			answer.Plain.HostKeyCheck = &proto.PlainSSHHostKeyCheck{Host: hc.HostName, User: hc.User, Port: hc.Port}
		}
		return transport.SSHOpenPlan{
			Host: answer.Host, ProfileID: answer.ProfileID, Config: answer.Config,
			HostConfig: answer.HostConfig, Plain: answer.Plain, PlainReason: string(answer.Reason),
			ProfileMatchAmbiguous: len(answer.Ambiguous) > 1,
		}, nil
	}
}
