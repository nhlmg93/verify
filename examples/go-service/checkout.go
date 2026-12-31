package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
)

// Bound a payment response so a broken peer cannot make the reader allocate or drain forever.
const maxPaymentBody = 64 << 20

// A checkout can be cancelled while the payment processor is deciding.
// A decline lets the shopper try again, but cancellation is final.
type checkout struct {
	paymentsURL        string
	status             string
	pending            net.Conn
	payment            chan paymentResult
	readerDone         chan struct{}
	acceptLateApproval bool
}

type paymentResult struct {
	approved bool
	err      error
}

func (c *checkout) handle(action string) (string, error) {
	switch action {
	case "Pay":
		if c.status != "ready" {
			return "", fmt.Errorf("cannot pay a %s order", c.status)
		}
		if err := c.authorize(); err != nil {
			return "", err
		}
		c.status = "authorizing"
	case "Cancel":
		// Cancelling the order cannot recall a request already sent.
		c.status = "cancelled"
	default:
		return "", fmt.Errorf("unknown checkout action %q", action)
	}
	return c.status, nil
}

// Split HTTP at the wire: return only after the whole request is written.
// A reader owned by the trial starts now, so Tear's reply write can complete
// before Settle. Settle alone changes status from the result.
func (c *checkout) authorize() error {
	req, err := http.NewRequest(http.MethodPost, c.paymentsURL+"/authorize", strings.NewReader(`{"cents":500}`))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	conn, err := net.Dial("tcp", req.URL.Host)
	if err != nil {
		return err
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return err
	}
	results := make(chan paymentResult, 1)
	done := make(chan struct{})
	c.pending = conn
	c.payment = results
	c.readerDone = done
	go func() {
		defer close(done)
		results <- readPayment(conn)
	}()
	return nil
}

// readPayment drains one complete response and parses the approval without
// touching checkout state. Closing conn releases both success and error paths.
func readPayment(conn net.Conn) paymentResult {
	defer conn.Close()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return paymentResult{err: err}
	}
	// Close the socket before Body.Close can try to drain an unbounded
	// or malformed response. The outer defer covers header parse errors.
	defer func() {
		_ = conn.Close()
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return paymentResult{err: fmt.Errorf("payment processor returned %s", resp.Status)}
	}
	if resp.ContentLength > maxPaymentBody {
		return paymentResult{err: fmt.Errorf("payment response body is %d bytes, over %d", resp.ContentLength, maxPaymentBody)}
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxPaymentBody + 1}
	var result struct {
		Approved bool `json:"approved"`
	}
	if err := json.NewDecoder(limited).Decode(&result); err != nil {
		return paymentResult{err: err}
	}
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return paymentResult{err: err}
	}
	if limited.N <= 0 {
		return paymentResult{err: fmt.Errorf("payment response body exceeds %d bytes", maxPaymentBody)}
	}
	return paymentResult{approved: result.Approved}
}

func (c *checkout) receivePayment() error {
	defer c.closePayment()
	if c.payment == nil {
		return fmt.Errorf("no payment request is pending")
	}
	result := <-c.payment
	if result.err != nil {
		return result.err
	}
	if result.approved {
		// The planted defect commits a late approval even after Cancel.
		if c.status != "cancelled" || c.acceptLateApproval {
			c.status = "paid"
		}
	} else if c.status != "cancelled" {
		c.status = "ready"
	}
	return nil
}

// A trial can also end with an unanswered payment, e.g. during shrinking.
func (c *checkout) closePayment() error {
	conn := c.pending
	done := c.readerDone
	c.pending = nil
	c.payment = nil
	c.readerDone = nil
	var err error
	if conn != nil {
		if closeErr := conn.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			err = closeErr
		}
	}
	if done != nil {
		<-done
	}
	return err
}
