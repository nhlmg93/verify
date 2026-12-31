// Command go-service tests a checkout against Tear's loopback payments service.
// Seed 23 shrinks away two declines, leaving Pay, Cancel and a late approval.
// From the repository root, set TOKEN to the tpbt1_ token printed on failure.
// Both planted runs exit 1; the same replay and a fresh batch pass when fixed.
//
//	CGO_ENABLED=0 go build -o /tmp/go-service ./examples/go-service
//	target/debug/tear test --host /tmp/go-service --plant-bug --seed 23 --runs 1
//	target/debug/tear test --host /tmp/go-service --plant-bug --replay "$TOKEN" --twice
//	target/debug/tear test --host /tmp/go-service --fixed --replay "$TOKEN" --twice
//	target/debug/tear test --host /tmp/go-service --fixed --seed 23 --runs 50
package main

import (
	"fmt"
	"log"
	"net/netip"
	"strings"

	"github.com/nhlmg93/verify/hosts/go"
)

const lateApprovalBug = "accept-late-approval"

var serviceTest = host.Test{
	ID:          "go-service",
	Description: "A late payment approval must not revive a cancelled order",
	Hosts:       []string{"checkout"},
	Services:    []string{"payments"},
	Bug:         lateApprovalBug,
	MaxSteps:    12,
	Open:        openCheckout,
}

func main() {
	if err := host.Serve(serviceTest); err != nil {
		log.Fatal(err)
	}
}

// Keep the service route and the live call ID in the action so the recording
// can associate the HTTP exchange with the step that answered it.
type checkoutAction struct {
	Checkout string        `json:"checkout,omitempty"`
	Payments *paymentReply `json:"payments,omitempty"`
}

type paymentReply struct {
	Call     string `json:"call"`
	Approved bool   `json:"approved"`
}

// Respond takes the entire HTTP/1.1 response, not just its body.
func (r paymentReply) response() host.ReplyPart {
	body := fmt.Sprintf(`{"approved":%t}`, r.Approved)
	const response = "HTTP/1.1 200 OK\r\n" +
		"Content-Type: application/json\r\n" +
		"Content-Length: %d\r\n" +
		"Connection: close\r\n\r\n%s"
	return host.Respond([]byte(fmt.Sprintf(response, len(body), body)))
}

func openCheckout(ctx *host.Context) (*host.Trial, error) {
	// Only dial the numeric loopback endpoint Tear bound for this trial.
	base := ctx.URLs["payments"]
	authority, ok := strings.CutPrefix(base, "http://")
	addr, err := netip.ParseAddrPort(authority)
	if !ok || err != nil || !addr.Addr().IsLoopback() {
		return nil, fmt.Errorf("expected a loopback payments service, got %q", base)
	}
	app := checkout{paymentsURL: base, status: "ready", acceptLateApproval: ctx.Bug == lateApprovalBug}
	want := "ready"
	awaitingPayment := false
	return &host.Trial{
		Apps: map[string]host.App{
			"checkout": {
				Handle: host.Handle(app.handle),
				// Tear performs ReplyService after Act returns, before Settle.
				// The trial-owned reader drains the reply as it is written;
				// Settle applies its result to the app state.
				Settle: func() error {
					if app.pending != nil && !awaitingPayment {
						return app.receivePayment()
					}
					return nil
				},
				Observe: func() any { return app.status },
				Close:   app.closePayment,
			},
		},
		State: func() any { return want },
		Choices: func(w *host.World) ([]host.Choice, error) {
			var choices []host.Choice
			switch app.status {
			case "ready":
				choices = append(choices, host.Exact(checkoutAction{Checkout: "Pay"}))
			case "authorizing":
				choices = append(choices, host.Exact(checkoutAction{Checkout: "Cancel"}))
			}
			for _, call := range w.Calls {
				for _, approved := range []bool{false, true} {
					choices = append(choices, host.Exact(checkoutAction{
						Payments: &paymentReply{Call: call.ID, Approved: approved},
					}))
				}
			}
			return choices, nil
		},
		Act: host.Act(func(w *host.World, action checkoutAction) error {
			if reply := action.Payments; reply != nil {
				if len(w.Calls) != 1 || w.Calls[0].ID != reply.Call {
					return fmt.Errorf("no open payment %q", reply.Call)
				}
				awaitingPayment = false
				if want != "cancelled" {
					want = "ready"
					if reply.Approved {
						want = "paid"
					}
				}
				return w.ReplyService(w.Calls[0], reply.response())
			}
			switch action.Checkout {
			case "Pay":
				want, awaitingPayment = "authorizing", true
			case "Cancel":
				want = "cancelled"
			}
			return w.Send("checkout", action.Checkout)
		}),
		Check: func(w *host.World) error {
			if err := host.Equal("checkout-status", want, w.Snapshots["checkout"]); err != nil {
				return err
			}
			return checkPaymentCalls(w.Calls, awaitingPayment)
		},
	}, nil
}

func checkPaymentCalls(calls []host.Call, awaitingPayment bool) error {
	if !awaitingPayment {
		return host.Equal("no-open-payment", 0, len(calls))
	}
	if err := host.Equal("one-open-payment", 1, len(calls)); err != nil {
		return err
	}
	call := calls[0]
	if call.Service != "payments" || call.Method != "POST" || call.Path != "/authorize" {
		return host.Assert(false, "payment-request", "expected POST /authorize at payments")
	}
	return host.Equal("payment-body", map[string]int{"cents": 500}, call.Body)
}
