// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// MSK's client ports, one per listener:
// https://docs.aws.amazon.com/msk/latest/developerguide/port-info.html
const (
	MSKPortPlaintext = 9092
	MSKPortTLS       = 9094
	MSKPortSCRAM     = 9096
	MSKPortIAM       = 9098
)

// MSK's clientBroker values (EncryptionInTransit.ClientBroker).
const (
	ClientBrokerTLS          = "TLS"
	ClientBrokerTLSPlaintext = "TLS_PLAINTEXT"
	ClientBrokerPlaintext    = "PLAINTEXT"
)

// MSK is one Amazon MSK provisioned cluster, reached by its real broker
// names and ports. The fields are aws_msk_cluster's arguments in camelCase
// (CreateCluster's, nested as Terraform nests them; docs/reference/msk.md
// maps each one),
// and so are the rules Validate enforces:
// https://docs.aws.amazon.com/msk/1.0/apireference/clusters.html
//
// IAM access control (clientAuthentication.sasl.iam, port 9098) goes through
// localiam (mskiam.go).
type MSK struct {
	BrokerNodeGroupInfo  *MSKBrokerNodeGroupInfo  `json:"brokerNodeGroupInfo,omitempty"`
	ClientAuthentication *MSKClientAuthentication `json:"clientAuthentication,omitempty"`
	ConfigurationInfo    *MSKConfigurationInfo    `json:"configurationInfo,omitempty"`
	EncryptionInfo       MSKEncryptionInfo        `json:"encryptionInfo"`
	ClusterName          string                   `json:"clusterName"`
	KafkaVersion         string                   `json:"kafkaVersion"`
	// Brokers are the broker hostnames AWS assigned, b-1 first. The cluster
	// id and cell in them (b-1.<name>.<id>.c<N>.kafka.<region>.amazonaws.com)
	// are chosen by AWS at creation, so they are given, not derived.
	Brokers []string `json:"brokers"`
	// ScramSecrets are the SCRAM users: the Secrets Manager secrets that
	// aws_msk_scram_secret_association associates, each {username, password}.
	ScramSecrets        []MSKScramSecret `json:"scramSecrets,omitempty"`
	NumberOfBrokerNodes int              `json:"numberOfBrokerNodes,omitempty"`

	// region is the file's, for the brokers' Availability Zone IDs.
	region string
	// voters and zones pin an installed cluster's quorum and zones (Grow).
	voters, zones int
	// serverlessBootstrap is set for a Serverless cluster (AsMSK).
	serverlessBootstrap string
}

// MSKBrokerNodeGroupInfo is broker_node_group_info. Only the number of
// client subnets matters here: it is the number of Availability Zones, which
// the broker count must be a multiple of and MSK's defaults depend on.
type MSKBrokerNodeGroupInfo struct {
	ClientSubnets []string `json:"clientSubnets,omitempty"`
}

// MSKEncryptionInfo is encryption_info.
type MSKEncryptionInfo struct {
	EncryptionInTransit MSKEncryptionInTransit `json:"encryptionInTransit"`
}

// MSKEncryptionInTransit is encryption_info.encryption_in_transit.
type MSKEncryptionInTransit struct {
	// InCluster defaults to true, as in AWS; SASL needs it.
	InCluster *bool `json:"inCluster,omitempty"`
	// ClientBroker is TLS (the default), TLS_PLAINTEXT or PLAINTEXT.
	ClientBroker string `json:"clientBroker,omitempty"`
}

// MSKClientAuthentication is client_authentication. Without it, as in AWS,
// clients are unauthenticated.
type MSKClientAuthentication struct {
	Sasl *MSKSasl `json:"sasl,omitempty"`
	// TLS is mutual TLS with AWS Private CA (mskmtls.go).
	TLS             *MSKTLSAuthentication `json:"tls,omitempty"`
	Unauthenticated bool                  `json:"unauthenticated,omitempty"`
}

// MSKSasl is client_authentication.sasl.
type MSKSasl struct {
	Scram bool `json:"scram,omitempty"`
	// IAM is IAM access control, through localiam (mskiam.go).
	IAM bool `json:"iam,omitempty"`
}

// MSKTLSAuthentication is client_authentication.tls.
type MSKTLSAuthentication struct {
	CertificateAuthorityArns []string `json:"certificateAuthorityArns,omitempty"`
}

// MSKScramSecret is one SCRAM user: the secret string's username and
// password. Password may name environment variables (${MSK_PASSWORD}), as
// RDS's masterPassword does.
type MSKScramSecret struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	passwordSet bool
}

// MSKConfigurationInfo is configuration_info: ServerProperties is the
// server_properties of the aws_msk_configuration it names.
type MSKConfigurationInfo struct {
	ServerProperties string `json:"serverProperties,omitempty"`
}

// kafkaImage is the stand-in's image for an MSK Kafka version.
type kafkaImage struct {
	image string
	// endOfSupport is set for a version MSK lists but no longer creates
	// clusters with.
	endOfSupport string
}

// kafkaVersions are the KafkaVersion values MSK accepts, each with the
// official apache/kafka image (KRaft only) that stands in for it, pinned to
// the newest patch, as MSK's ".x" versions follow it. The ZooKeeper and
// KRaft spellings of a version run the same image:
// https://docs.aws.amazon.com/msk/latest/developerguide/supported-kafka-versions.html
var kafkaVersions = map[string]kafkaImage{
	"3.6.0":       {endOfSupport: "2026-06-01"},
	"3.7.x":       {endOfSupport: "2026-09-01"},
	"3.7.x.kraft": {endOfSupport: "2026-09-01"},
	"3.8.x":       {image: "apache/kafka:3.8.1"},
	"3.8.x.kraft": {image: "apache/kafka:3.8.1"},
	"3.9.x":       {image: "apache/kafka:3.9.2"},
	"3.9.x.kraft": {image: "apache/kafka:3.9.2"},
	"4.0.x.kraft": {image: "apache/kafka:4.0.2"},
	"4.1.x.kraft": {image: "apache/kafka:4.1.2"},
	"4.2.x.kraft": {image: "apache/kafka:4.2.2"},
}

// Image is the stand-in's image; it assumes Validate passed.
func (m MSK) Image() string { return kafkaVersions[m.KafkaVersion].image }

// ClientBroker is the effective clientBroker setting.
func (m MSK) ClientBroker() string { return m.EncryptionInfo.EncryptionInTransit.ClientBroker }

// Unauthenticated reports whether unauthenticated access is on: always
// without a client_authentication block, as in AWS.
func (m MSK) Unauthenticated() bool {
	return m.ClientAuthentication == nil || m.ClientAuthentication.Unauthenticated
}

// Scram reports whether SASL/SCRAM is on.
func (m MSK) Scram() bool {
	a := m.ClientAuthentication
	return a != nil && a.Sasl != nil && a.Sasl.Scram
}

// PlaintextListener reports whether port 9092 (plaintext) is open.
func (m MSK) PlaintextListener() bool { return m.ClientBroker() != ClientBrokerTLS }

// TLSListener reports whether port 9094 (TLS) is open: TLS is allowed, and
// unauthenticated access or mutual TLS is on.
func (m MSK) TLSListener() bool {
	return m.ClientBroker() != ClientBrokerPlaintext && (m.Unauthenticated() || m.MutualTLS())
}

// ScramListener reports whether port 9096 (SASL/SCRAM over TLS) is open.
func (m MSK) ScramListener() bool { return m.Scram() }

// UsesTLS reports whether any listener serves TLS.
func (m MSK) UsesTLS() bool { return m.TLSListener() || m.ScramListener() || m.IAMListener() }

// IAMListener reports whether port 9098 (SASL/IAM over TLS, through
// localiam) is open.
func (m MSK) IAMListener() bool {
	a := m.ClientAuthentication
	return a != nil && a.Sasl != nil && a.Sasl.IAM
}

// Zones is the number of Availability Zones: the client subnets, or when
// none are given 3 for a broker count that 3 divides and 2 otherwise.
func (m MSK) Zones() int {
	if m.zones > 0 {
		return m.zones
	}
	if m.BrokerNodeGroupInfo != nil && len(m.BrokerNodeGroupInfo.ClientSubnets) > 0 {
		return len(m.BrokerNodeGroupInfo.ClientSubnets)
	}
	if len(m.Brokers)%3 == 0 {
		return 3
	}
	return 2
}

// Name is the base of the stand-in's object names in the cluster:
// msk-<clusterName> when that is a short DNS label, else a shortened,
// hashed form (MSK cluster names allow any character).
func (m MSK) Name() string {
	n := strings.ToLower(m.ClusterName)
	if len(n) <= 40 && dnsLabel.MatchString(n) {
		return "msk-" + n
	}
	sum := sha256.Sum256([]byte(m.ClusterName))
	clean := strings.Trim(nonAlnum.ReplaceAllString(n, "-"), "-")
	if len(clean) > 30 {
		clean = strings.TrimRight(clean[:30], "-")
	}
	if clean == "" {
		return "msk-" + hex.EncodeToString(sum[:4])
	}
	return "msk-" + clean + "-" + hex.EncodeToString(sum[:4])
}

// BrokerServiceName is the in-cluster Service broker i (0-based) resolves to.
func (m MSK) BrokerServiceName(i int) string { return fmt.Sprintf("%s-b-%d", m.Name(), i+1) }

// Voters is how many brokers are also KRaft controllers: up to three.
func (m MSK) Voters() int {
	if m.voters > 0 {
		return m.voters
	}
	return min(len(m.Brokers), 3)
}

// KafkaClusterID is the Kafka cluster id the brokers format their storage
// with: stable for a cluster name, in Kafka's base64 UUID form.
func (m MSK) KafkaClusterID() string {
	sum := sha256.Sum256([]byte("kind-aws/msk/" + m.ClusterName))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// ServerProperties is configurationInfo's server.properties as key-value
// pairs, in file order; it assumes Validate passed.
func (m MSK) ServerProperties() [][2]string {
	if m.ConfigurationInfo == nil {
		return nil
	}
	out, _ := parseServerProperties(m.ConfigurationInfo.ServerProperties)
	return out
}

func (m *MSK) defaults(getenv func(string) string) {
	t := &m.EncryptionInfo.EncryptionInTransit
	if t.ClientBroker == "" {
		t.ClientBroker = ClientBrokerTLS
	}
	for i, b := range m.Brokers {
		// DNS names are case-insensitive, and AWS's examples are mixed case;
		// clients and CoreDNS see them lowercase.
		m.Brokers[i] = strings.ToLower(b)
	}
	if m.NumberOfBrokerNodes == 0 {
		m.NumberOfBrokerNodes = len(m.Brokers)
	}
	for i := range m.ScramSecrets {
		s := &m.ScramSecrets[i]
		s.passwordSet = s.Password != ""
		s.Password = os.Expand(s.Password, getenv)
	}
}

var (
	nonAlnum    = regexp.MustCompile(`[^a-z0-9]+`)
	brokerLabel = regexp.MustCompile(`^b-([1-9]\d*)$`)
	// scramWord is what a SCRAM username or password may hold here: they
	// pass through kafka-configs, whose syntax reserves , [ ] and quotes.
	scramWord = regexp.MustCompile(`^[^\s,\[\]"']+$`)
	// propertyKey is a server.properties key.
	propertyKey = regexp.MustCompile(`^[a-z][a-z0-9._-]*$`)
)

// ownedProperties are server.properties keys the stand-in sets itself: they
// are how it emulates MSK's listeners and KRaft, and MSK does not let a
// configuration set them either.
var ownedProperties = []string{
	"advertised.listeners", "authorizer.class.name", "broker.id", "broker.rack", "controller.listener.names",
	"controller.quorum.bootstrap.servers",
	"controller.quorum.voters", "inter.broker.listener.name", "listener.security.protocol.map", "listeners",
	"log.dir", "log.dirs", "metadata.log.dir", "node.id", "process.roles", "sasl.enabled.mechanisms",
	"sasl.mechanism.controller.protocol", "sasl.mechanism.inter.broker.protocol", "security.inter.broker.protocol",
	"super.users",
}

func ownedProperty(k string) bool {
	return slices.Contains(ownedProperties, k) || strings.HasPrefix(k, "ssl.") ||
		strings.HasPrefix(k, "listener.name.") || strings.HasPrefix(k, "zookeeper.")
}

// parseServerProperties reads key=value lines, skipping blanks and comments.
func parseServerProperties(s string) ([][2]string, []error) {
	var out [][2]string
	var errs []error
	for i, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "!") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case !ok || !propertyKey.MatchString(k):
			errs = append(errs, fmt.Errorf("serverProperties line %d: want key=value, got %q", i+1, l))
		case ownedProperty(k):
			errs = append(errs, fmt.Errorf("serverProperties: %s is set by MSK (and by kind-aws), not by a configuration", k))
		default:
			out = append(out, [2]string{k, v})
		}
	}
	return out, errs
}

// validateMSK reports every problem in the msk: section.
func (f *File) validateMSK() []error {
	var errs []error
	names, objs, hosts := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range f.MSK {
		errs = append(errs, m.validate()...)
		if names[m.ClusterName] {
			errs = append(errs, fmt.Errorf("msk %s: clusterName appears twice", m.ClusterName))
		}
		names[m.ClusterName] = true
		if objs[m.Name()] {
			errs = append(errs, fmt.Errorf("msk %s: clusterName maps to %s, as another cluster's does", m.ClusterName, m.Name()))
		}
		objs[m.Name()] = true
		for _, b := range m.Brokers {
			if hosts[b] {
				errs = append(errs, fmt.Errorf("msk %s: broker %s is another broker's name too", m.ClusterName, b))
			}
			hosts[b] = true
		}
	}
	return errs
}

func (m MSK) validate() []error {
	var errs []error
	bad := func(format string, a ...any) {
		errs = append(errs, fmt.Errorf("msk %s: "+format, append([]any{m.ClusterName}, a...)...))
	}
	if n := len(m.ClusterName); n < 1 || n > 64 {
		bad("clusterName must be 1 to 64 characters")
	}
	m.validateVersion(bad)
	m.validateBrokers(bad)
	m.validateAuth(bad)
	for _, s := range m.ScramSecrets {
		if !scramWord.MatchString(s.Username) {
			bad("scramSecrets: username %q must be nonempty, without whitespace, commas, brackets or quotes", s.Username)
		}
		if s.Password != "" && !scramWord.MatchString(s.Password) {
			bad("scramSecrets %s: the password must not contain whitespace, commas, brackets or quotes", s.Username)
		}
	}
	if m.ConfigurationInfo != nil {
		_, perrs := parseServerProperties(m.ConfigurationInfo.ServerProperties)
		for _, e := range perrs {
			bad("configurationInfo: %v", e)
		}
	}
	return errs
}

func (m MSK) validateVersion(bad func(string, ...any)) {
	v, ok := kafkaVersions[m.KafkaVersion]
	switch {
	case !ok:
		bad("MSK does not offer kafkaVersion %q (it offers %s)", m.KafkaVersion, offeredKafkaVersions())
	case v.endOfSupport != "":
		bad("kafkaVersion %s reached MSK's end of support on %s, and MSK creates no new clusters with it",
			m.KafkaVersion, v.endOfSupport)
	}
}

func offeredKafkaVersions() string {
	var vs []string
	for v, img := range kafkaVersions {
		if img.endOfSupport == "" {
			vs = append(vs, v)
		}
	}
	slices.Sort(vs)
	return strings.Join(vs, ", ")
}

// validateBrokers checks the broker count against MSK's rule (brokers are
// spread evenly over 2 or 3 Availability Zones, so the count is a multiple of
// the zone count, and at least one per zone) and the broker names against
// the shape AWS gives them.
func (m MSK) validateBrokers(bad func(string, ...any)) {
	m.validateBrokerCount(bad)
	m.validateBrokerNames(bad)
}

func (m MSK) validateBrokerCount(bad func(string, ...any)) {
	n := len(m.Brokers)
	if m.NumberOfBrokerNodes != n {
		bad("numberOfBrokerNodes is %d but %d brokers are named", m.NumberOfBrokerNodes, n)
	}
	if g := m.BrokerNodeGroupInfo; g != nil && len(g.ClientSubnets) > 0 {
		if z := len(g.ClientSubnets); z != 2 && z != 3 {
			bad("brokerNodeGroupInfo.clientSubnets must be two or three subnets (one per Availability Zone)")
		} else if n%z != 0 {
			bad("%d brokers cannot be spread evenly over %d Availability Zones; MSK needs a multiple of %d", n, z, z)
		}
	} else if n < 2 || (n%2 != 0 && n%3 != 0) {
		bad("%d brokers: MSK needs at least one per Availability Zone over two or three zones, "+
			"so a multiple of 2 or 3", n)
	}
}

func (m MSK) validateBrokerNames(bad func(string, ...any)) {
	var domain string
	for i, b := range m.Brokers {
		label, rest, _ := strings.Cut(b, ".")
		sub := brokerLabel.FindStringSubmatch(label)
		switch {
		case !hostName.MatchString(b) || sub == nil || !strings.Contains(rest, "."):
			bad("broker %q is not an MSK broker name (b-<n>.<cluster>.<id>.c<n>.kafka.<region>.amazonaws.com)", b)
			continue
		case sub[1] != strconv.Itoa(i+1):
			bad("broker %s is listed %d; list the brokers in order, b-1 first", b, i+1)
		}
		if domain == "" {
			domain = rest
		} else if rest != domain {
			bad("broker %s is not in %s, as b-1 is; one cluster's brokers share one domain", b, domain)
		}
	}
}

// validateAuth checks MSK's rules for client authentication and encryption
// in transit (the Sasl, Tls and ClientBroker notes in the API reference).
func (m MSK) validateAuth(bad func(string, ...any)) {
	cb := m.ClientBroker()
	switch cb {
	case ClientBrokerTLS, ClientBrokerTLSPlaintext, ClientBrokerPlaintext:
	default:
		bad("encryptionInfo.encryptionInTransit.clientBroker %q must be TLS, TLS_PLAINTEXT or PLAINTEXT", cb)
	}
	if len(m.ScramSecrets) > 0 && !m.Scram() {
		bad("scramSecrets need clientAuthentication.sasl.scram, as AWS's secret association does")
	}
	a := m.ClientAuthentication
	if a == nil {
		return
	}
	sasl := a.Sasl != nil && (a.Sasl.Scram || a.Sasl.IAM)
	if !a.Unauthenticated && !sasl && a.TLS == nil {
		bad("clientAuthentication enables no method: set unauthenticated, sasl.scram, sasl.iam or tls")
	}
	if sasl {
		m.validateSasl(bad)
	}
	if a.TLS != nil {
		m.validateMutualTLS(bad)
	}
}

// validateSasl checks what SASL needs of encryption in transit.
func (m MSK) validateSasl(bad func(string, ...any)) {
	if in := m.EncryptionInfo.EncryptionInTransit.InCluster; in != nil && !*in {
		bad("SASL needs encryptionInfo.encryptionInTransit.inCluster, as in AWS")
	}
	switch cb := m.ClientBroker(); {
	case cb == ClientBrokerPlaintext:
		bad("SASL needs clientBroker TLS or TLS_PLAINTEXT, as in AWS (SCRAM and IAM run over TLS)")
	case cb == ClientBrokerTLSPlaintext && !m.ClientAuthentication.Unauthenticated:
		bad("SASL with clientBroker TLS_PLAINTEXT needs unauthenticated too, as in AWS")
	}
}

// validateMSKSecrets reports a SCRAM password that came out empty.
func (f *File) validateMSKSecrets() error {
	var errs []error
	for _, m := range f.MSK {
		for _, s := range m.ScramSecrets {
			if s.Password == "" {
				what := "is empty"
				if s.passwordSet {
					what += " (is its environment variable set?)"
				}
				errs = append(errs, fmt.Errorf("msk %s: scramSecrets %s: password %s", m.ClusterName, s.Username, what))
			}
		}
	}
	return errors.Join(errs...)
}

// Bootstrap is the cluster's bootstrap broker string on its first client
// listener (plaintext, else TLS, else SASL/SCRAM, else SASL/IAM), as MSK's
// GetBootstrapBrokers reports it: every broker's name with the port.
func (m MSK) Bootstrap() string {
	if m.serverlessBootstrap != "" {
		// Serverless gives one name, on IAM's port.
		return fmt.Sprintf("%s:%d", m.serverlessBootstrap, MSKPortIAM)
	}
	port := MSKPortSCRAM
	switch {
	case m.PlaintextListener():
		port = MSKPortPlaintext
	case m.TLSListener():
		port = MSKPortTLS
	case !m.ScramListener() && m.IAMListener():
		port = MSKPortIAM
	}
	hosts := make([]string, len(m.Brokers))
	for i, b := range m.Brokers {
		hosts[i] = fmt.Sprintf("%s:%d", b, port)
	}
	return strings.Join(hosts, ",")
}
