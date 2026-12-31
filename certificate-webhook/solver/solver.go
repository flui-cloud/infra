// Package solver answers the DNS-01 challenges of cert-manager with a provider
// module.
package solver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cert-manager/cert-manager/pkg/acme/webhook"
	"github.com/cert-manager/cert-manager/pkg/acme/webhook/apis/acme/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/flui-cloud/infra/certificate-webhook/host"
	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

const (
	// Group and Name are what an issuer calls this solver by.
	Group = "acme.flui.cloud"
	Name  = "dns01"

	// The API server gives up on a call after 60 seconds.
	allowed = 50 * time.Second
	// together bounds the modules running at the same time.
	together = 4
	ttl      = 60
)

type Solver struct {
	library   host.Library
	namespace string
	client    kubernetes.Interface
	allowed   time.Duration
	slots     chan struct{}
}

var _ webhook.Solver = (*Solver)(nil)

// refusal is an answer that trying again does not change.
type refusal struct{ error }

// New answers challenges with the credentials of one namespace only.
func New(library host.Library, namespace string) *Solver {
	return &Solver{library: library, namespace: namespace, allowed: allowed, slots: make(chan struct{}, together)}
}

func (s *Solver) Name() string { return Name }

func (s *Solver) Initialize(config *rest.Config, _ <-chan struct{}) error {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return err
	}
	s.client = client
	return nil
}

// Present adds the value of the challenge beside those already there.
func (s *Solver) Present(ch *v1alpha1.ChallengeRequest) error {
	return s.answer("present", ch, func(d domain) error {
		found, err := d.held()
		if err != nil || len(found) > 0 {
			return err
		}
		return d.call("dns.create", contract.DNSRecordParams{Record: contract.DNSRecord{
			Zone: d.record.zone, Name: d.record.name, Type: "TXT", Value: d.record.value, TTL: ttl}}, nil)
	})
}

// CleanUp removes the value of the challenge and leaves every other one.
//
// cert-manager keeps a Challenge, and with it its namespace, from being deleted
// until this succeeds. What Present refused has nothing to remove; a credential
// that is gone since leaves its value behind.
func (s *Solver) CleanUp(ch *v1alpha1.ChallengeRequest) error {
	err := s.answer("clean up", ch, func(d domain) error {
		found, err := d.held()
		if protocol.Is(err, protocol.NotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, r := range found {
			if err := d.call("dns.delete", contract.DNSRecordParams{Record: r}, nil); err != nil && !protocol.Is(err, protocol.NotFound) {
				return err
			}
		}
		return nil
	})
	if errors.As(err, new(refusal)) {
		return nil
	}
	return err
}

func (s *Solver) answer(action string, ch *v1alpha1.ChallengeRequest, do func(domain) error) error {
	provider, r, err := s.attempt(ch, do)
	if err != nil {
		klog.ErrorS(err, "The challenge was not answered", "action", action, "provider", provider, "zone", r.zone, "name", r.name)
		return err
	}
	klog.InfoS("The challenge was answered", "action", action, "provider", provider, "zone", r.zone, "name", r.name)
	return nil
}

func (s *Solver) admit(ch *v1alpha1.ChallengeRequest) (m host.Module, c config, r record, err error) {
	// An Issuer of another namespace would otherwise spend a credential its
	// owner cannot read.
	if ch.ResourceNamespace != s.namespace {
		return m, c, r, fmt.Errorf("only a ClusterIssuer, or an Issuer in %s, can use this solver", s.namespace)
	}
	if c, err = readConfig(ch); err != nil {
		return m, c, r, err
	}
	if m, err = s.library.Find(c.Provider); err != nil {
		return m, c, r, err
	}
	r, err = readRecord(ch)
	return m, c, r, err
}

func (s *Solver) attempt(ch *v1alpha1.ChallengeRequest, do func(domain) error) (string, record, error) {
	module, c, r, err := s.admit(ch)
	if err != nil {
		return module.ID, r, refusal{err}
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.allowed)
	defer cancel()
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return module.ID, r, errors.New("too many challenges are being answered at once")
	}
	connection, err := s.connection(ctx, module, c.Credential.Name)
	if err != nil {
		return module.ID, r, err
	}
	session, err := module.Start(ctx)
	if err != nil {
		return module.ID, r, err
	}
	defer session.Close()
	if err := do(domain{ctx, session, connection, r}); err != nil {
		return module.ID, r, errors.New(protocol.Redact(connection, err.Error()))
	}
	return module.ID, r, nil
}

// connection fills in the form of the module from a Secret whose keys are the
// keys of its fields.
func (s *Solver) connection(ctx context.Context, m host.Module, name string) (*protocol.Connection, error) {
	if s.client == nil {
		return nil, errors.New("the solver is still starting")
	}
	secret, err := s.client.CoreV1().Secrets(s.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		unread := fmt.Errorf("the credential of %s could not be read: %w", m.ID, err)
		// A Secret its role does not name is forbidden, whether it exists or not.
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			return nil, refusal{unread}
		}
		return nil, unread
	}
	c := &protocol.Connection{ID: m.ID, Secrets: map[string]string{}, Settings: map[string]string{}}
	for _, field := range m.Fields {
		value := string(secret.Data[field.Key])
		switch {
		case value == "" && field.Required:
			return nil, refusal{fmt.Errorf("the Secret %s has no %q, which %s needs", name, field.Key, m.ID)}
		case value == "":
		case field.Secret:
			c.Secrets[field.Key] = value
		default:
			c.Settings[field.Key] = value
		}
	}
	return c, nil
}

// domain is a running module and the one value it is started for.
type domain struct {
	ctx        context.Context
	session    *host.Session
	connection *protocol.Connection
	record     record
}

func (d domain) call(method string, params, result any) error {
	return d.session.Call(d.ctx, method, d.connection, params, result)
}

// held finds the value. Providers give a TXT value back with or without quotes.
func (d domain) held() ([]contract.DNSRecord, error) {
	var all contract.DNSRecordsResult
	err := d.call("dns.records", contract.DNSRecordsParams{Zone: d.record.zone, Name: d.record.name, Type: "TXT"}, &all)
	found := []contract.DNSRecord{}
	for _, r := range all.Records {
		if r.Type == "TXT" && strings.EqualFold(r.Name, d.record.name) && strings.Trim(r.Value, `"`) == d.record.value {
			found = append(found, r)
		}
	}
	return found, err
}
