// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package awsapitest proves the AWS API gateway (addons/awsapi) against the
// AWS SDK's own clients: the addons module may not depend on the SDK, so its
// protocols are checked from here, by the code that reads them in practice.
package awsapitest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/kafka"
	kafkatypes "github.com/aws/aws-sdk-go-v2/service/kafka/types"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/blairham/kind-aws/addons/awsapi"
	"github.com/blairham/kind-aws/addons/config"
)

const services = `
api: {}
rds:
  - endpoint: app-db.abc123.us-east-1.rds.amazonaws.com
    version: "8.4"
    masterUsername: admin
    masterPassword: secret
    storage: 20Gi
    iamDatabaseAuthenticationEnabled: true
    resourceId: db-ABCDEFGHIJKLMNOPQRSTUVWXY1
  - endpoint: reports.abc123.us-east-1.rds.amazonaws.com
    engine: postgres
    version: "17"
    dbName: reports
    masterUsername: postgres
    masterPassword: secret
elasticache:
  - primaryEndpoint: master.my-redis.abc123.use1.cache.amazonaws.com
    readerEndpoint: replica.my-redis.abc123.use1.cache.amazonaws.com
    engine: valkey
    engineVersion: "8.0"
    numCacheClusters: 2
    transitEncryptionEnabled: true
    authToken: a-token-of-sixteen-chars
  - configurationEndpoint: clustercfg.sessions.abc123.use1.cache.amazonaws.com
    clusterMode: enabled
    numNodeGroups: 2
    replicasPerNodeGroup: 1
    engine: valkey
    engineVersion: "8.0"
msk:
  - clusterName: orders
    kafkaVersion: "3.9.x.kraft"
    brokers:
      - b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com
      - b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com
    brokerNodeGroupInfo:
      clientSubnets: [subnet-a, subnet-b]
    encryptionInfo:
      encryptionInTransit:
        clientBroker: TLS_PLAINTEXT
    clientAuthentication:
      unauthenticated: true
      sasl: {iam: true}
mskServerless:
  - clusterName: events
    bootstrap: boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com
    vpcConfigs:
      - subnetIds: [subnet-0a1b, subnet-2c3d]
    clientAuthentication: {sasl: {iam: {enabled: true}}}
`

// relayed is a relayed service's server: it records what reached it.
type relayed struct {
	host, auth, path string
}

// gateway serves the gateway over the file above, with S3 and STS relayed
// to recorders, and returns an AWS config pointed at it.
func gateway(t *testing.T) (aws.Config, map[string]*relayed) {
	t.Helper()
	f, err := config.ParseServices([]byte(services), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*relayed{}
	relays := map[string]http.Handler{}
	for name, body := range map[string]string{
		"s3": `<?xml version="1.0" encoding="UTF-8"?><ListAllMyBucketsResult><Buckets><Bucket><Name>data</Name></Bucket></Buckets></ListAllMyBucketsResult>`,
		"sts": `<GetCallerIdentityResponse><GetCallerIdentityResult><Arn>arn:aws:sts::000000000000:assumed-role/app/s</Arn>` +
			`<UserId>AROA:s</UserId><Account>000000000000</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`,
	} {
		rec := &relayed{}
		got[name] = rec
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec.host, rec.auth, rec.path = r.Host, r.Header.Get("Authorization"), r.URL.Path
			w.Header().Set("Content-Type", "text/xml")
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(backend.Close)
		u, _ := url.Parse(backend.URL)
		relays[name] = awsapi.Relay(u)
	}
	srv := httptest.NewServer(&awsapi.Gateway{
		State:  func(context.Context) (*config.File, error) { return f, nil },
		Relays: relays,
	})
	t.Cleanup(srv.Close)
	return aws.Config{
		Region:       "us-east-1",
		Credentials:  credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", ""),
		BaseEndpoint: aws.String(srv.URL),
	}, got
}

func TestRDSDescribeDBInstances(t *testing.T) {
	cfg, _ := gateway(t)
	c := rds.NewFromConfig(cfg)
	out, err := c.DescribeDBInstances(t.Context(), &rds.DescribeDBInstancesInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.DBInstances) != 2 {
		t.Fatalf("got %d instances, want 2", len(out.DBInstances))
	}
	db := out.DBInstances[0]
	if aws.ToString(db.DBInstanceIdentifier) != "app-db" ||
		aws.ToString(db.Endpoint.Address) != "app-db.abc123.us-east-1.rds.amazonaws.com" ||
		aws.ToInt32(db.Endpoint.Port) != 3306 || aws.ToString(db.Engine) != "mysql" ||
		aws.ToString(db.EngineVersion) != "8.4" || aws.ToString(db.MasterUsername) != "admin" ||
		!aws.ToBool(db.IAMDatabaseAuthenticationEnabled) || aws.ToInt32(db.AllocatedStorage) != 20 ||
		aws.ToString(db.DbiResourceId) != "db-ABCDEFGHIJKLMNOPQRSTUVWXY1" ||
		aws.ToString(db.DBInstanceArn) != "arn:aws:rds:us-east-1:000000000000:db:app-db" ||
		aws.ToString(db.DBInstanceStatus) != "available" {
		t.Errorf("app-db: %+v", db)
	}
	pg := out.DBInstances[1]
	if aws.ToString(pg.Engine) != "postgres" || aws.ToInt32(pg.Endpoint.Port) != 5432 ||
		aws.ToString(pg.DBName) != "reports" {
		t.Errorf("reports: %+v", pg)
	}

	one, err := c.DescribeDBInstances(t.Context(),
		&rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String("reports")})
	if err != nil || len(one.DBInstances) != 1 {
		t.Fatalf("by identifier: %v, %+v", err, one)
	}
	_, err = c.DescribeDBInstances(t.Context(), &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String("nope")})
	wantCode(t, err, "DBInstanceNotFound")
}

func TestRDSUnimplementedActionIsAnError(t *testing.T) {
	cfg, _ := gateway(t)
	_, err := rds.NewFromConfig(cfg).DescribeDBClusters(t.Context(), &rds.DescribeDBClustersInput{})
	wantCode(t, err, "InvalidAction")
}

func TestElastiCacheDescribeReplicationGroups(t *testing.T) {
	cfg, _ := gateway(t)
	c := elasticache.NewFromConfig(cfg)
	out, err := c.DescribeReplicationGroups(t.Context(), &elasticache.DescribeReplicationGroupsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.ReplicationGroups) != 2 {
		t.Fatalf("got %d groups, want 2", len(out.ReplicationGroups))
	}
	g := out.ReplicationGroups[0]
	ng := g.NodeGroups[0]
	if aws.ToString(g.ReplicationGroupId) != "my-redis" || aws.ToBool(g.ClusterEnabled) ||
		!aws.ToBool(g.TransitEncryptionEnabled) || !aws.ToBool(g.AuthTokenEnabled) ||
		aws.ToString(ng.PrimaryEndpoint.Address) != "master.my-redis.abc123.use1.cache.amazonaws.com" ||
		aws.ToString(ng.ReaderEndpoint.Address) != "replica.my-redis.abc123.use1.cache.amazonaws.com" ||
		aws.ToInt32(ng.PrimaryEndpoint.Port) != 6379 || len(g.MemberClusters) != 2 || len(ng.NodeGroupMembers) != 2 ||
		aws.ToString(g.ARN) != "arn:aws:elasticache:us-east-1:000000000000:replicationgroup:my-redis" {
		t.Errorf("my-redis: %+v", g)
	}
	s := out.ReplicationGroups[1]
	if aws.ToString(s.ReplicationGroupId) != "sessions" || !aws.ToBool(s.ClusterEnabled) ||
		aws.ToString(s.ConfigurationEndpoint.Address) != "clustercfg.sessions.abc123.use1.cache.amazonaws.com" ||
		len(s.NodeGroups) != 2 || len(s.MemberClusters) != 4 ||
		aws.ToString(s.NodeGroups[1].NodeGroupMembers[0].ReadEndpoint.Address) !=
			"sessions-0002-001.sessions.abc123.use1.cache.amazonaws.com" {
		t.Errorf("sessions: %+v", s)
	}
	_, err = c.DescribeReplicationGroups(t.Context(),
		&elasticache.DescribeReplicationGroupsInput{ReplicationGroupId: aws.String("nope")})
	wantCode(t, err, "ReplicationGroupNotFoundFault")
}

func TestKafka(t *testing.T) {
	cfg, _ := gateway(t)
	c := kafka.NewFromConfig(cfg)
	v1, err := c.ListClusters(t.Context(), &kafka.ListClustersInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v1.ClusterInfoList) != 1 || aws.ToString(v1.ClusterInfoList[0].ClusterName) != "orders" {
		t.Fatalf("ListClusters lists provisioned clusters only: %+v", v1.ClusterInfoList)
	}
	orders := v1.ClusterInfoList[0]
	if orders.State != kafkatypes.ClusterStateActive || aws.ToInt32(orders.NumberOfBrokerNodes) != 2 ||
		aws.ToString(orders.CurrentBrokerSoftwareInfo.KafkaVersion) != "3.9.x.kraft" ||
		orders.EncryptionInfo.EncryptionInTransit.ClientBroker != kafkatypes.ClientBrokerTlsPlaintext ||
		!aws.ToBool(orders.ClientAuthentication.Sasl.Iam.Enabled) ||
		!strings.HasPrefix(aws.ToString(orders.ClusterArn), "arn:aws:kafka:us-east-1:000000000000:cluster/orders/") {
		t.Errorf("orders: %+v", orders)
	}

	v2, err := c.ListClustersV2(t.Context(), &kafka.ListClustersV2Input{})
	if err != nil {
		t.Fatal(err)
	}
	if len(v2.ClusterInfoList) != 2 || v2.ClusterInfoList[1].ClusterType != kafkatypes.ClusterTypeServerless ||
		v2.ClusterInfoList[1].Serverless == nil || v2.ClusterInfoList[0].Provisioned == nil {
		t.Fatalf("ListClustersV2: %+v", v2.ClusterInfoList)
	}
	events := v2.ClusterInfoList[1]

	d, err := c.DescribeCluster(t.Context(), &kafka.DescribeClusterInput{ClusterArn: orders.ClusterArn})
	if err != nil || aws.ToString(d.ClusterInfo.ClusterName) != "orders" {
		t.Fatalf("DescribeCluster: %v %+v", err, d)
	}
	_, err = c.DescribeCluster(t.Context(), &kafka.DescribeClusterInput{ClusterArn: events.ClusterArn})
	wantCode(t, err, "BadRequestException")
	d2, err := c.DescribeClusterV2(t.Context(), &kafka.DescribeClusterV2Input{ClusterArn: events.ClusterArn})
	if err != nil || aws.ToString(d2.ClusterInfo.ClusterName) != "events" {
		t.Fatalf("DescribeClusterV2: %v %+v", err, d2)
	}

	b, err := c.GetBootstrapBrokers(t.Context(), &kafka.GetBootstrapBrokersInput{ClusterArn: orders.ClusterArn})
	if err != nil {
		t.Fatal(err)
	}
	const names = "b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com:%s,b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com:%s"
	if aws.ToString(b.BootstrapBrokerString) != strings.ReplaceAll(names, "%s", "9092") ||
		aws.ToString(b.BootstrapBrokerStringTls) != strings.ReplaceAll(names, "%s", "9094") ||
		aws.ToString(b.BootstrapBrokerStringSaslIam) != strings.ReplaceAll(names, "%s", "9098") ||
		b.BootstrapBrokerStringSaslScram != nil {
		t.Errorf("orders' brokers: %+v", b)
	}
	sb, err := c.GetBootstrapBrokers(t.Context(), &kafka.GetBootstrapBrokersInput{ClusterArn: events.ClusterArn})
	if err != nil || aws.ToString(sb.BootstrapBrokerStringSaslIam) !=
		"boot-x7k2m9qa.c2.kafka-serverless.us-east-1.amazonaws.com:9098" {
		t.Errorf("events' brokers: %v %+v", err, sb)
	}

	_, err = c.DescribeCluster(t.Context(), &kafka.DescribeClusterInput{
		ClusterArn: aws.String("arn:aws:kafka:us-east-1:000000000000:cluster/nope/x-1"),
	})
	wantCode(t, err, "NotFoundException")
}

// TestRelaysKeepTheSignedRequest: S3 and STS reach their own servers with
// the Host and Authorization the client signed, so they can verify them.
func TestRelaysKeepTheSignedRequest(t *testing.T) {
	cfg, got := gateway(t)
	host := strings.TrimPrefix(aws.ToString(cfg.BaseEndpoint), "http://")

	id, err := sts.NewFromConfig(cfg).GetCallerIdentity(t.Context(), &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(id.Account) != "000000000000" || got["sts"].host != host ||
		!strings.Contains(got["sts"].auth, "/us-east-1/sts/aws4_request") {
		t.Errorf("sts: %+v, reached as %+v", id, got["sts"])
	}

	c := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })
	b, err := c.ListBuckets(t.Context(), &s3.ListBucketsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Buckets) != 1 || got["s3"].host != host || !strings.Contains(got["s3"].auth, "/s3/aws4_request") {
		t.Errorf("s3: %+v, reached as %+v", b, got["s3"])
	}
}

func TestUnknownServiceIsNotImplemented(t *testing.T) {
	cfg, _ := gateway(t)
	// EKS is REST-JSON: the SDK reads the error type from X-Amzn-ErrorType.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, aws.ToString(cfg.BaseEndpoint)+"/clusters", nil)
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261225/us-east-1/eks/aws4_request, SignedHeaders=host, Signature=0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotImplemented || resp.Header.Get("X-Amzn-Errortype") != "NotImplemented" ||
		!strings.Contains(string(b), `"message":"kind-aws has no stand-in for the eks API"`) {
		t.Errorf("got %d %v %s", resp.StatusCode, resp.Header, b)
	}
}

// TestUnknownQueryServiceIsNotImplemented: a query protocol request (here
// SimpleDB's, which kind-aws has no stand-in for) gets its error as XML.
func TestUnknownQueryServiceIsNotImplemented(t *testing.T) {
	cfg, _ := gateway(t)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, aws.ToString(cfg.BaseEndpoint)+"/",
		strings.NewReader("Action=ListDomains&Version=2009-04-15"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20261225/us-east-1/sdb/aws4_request, SignedHeaders=host, Signature=0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotImplemented || !strings.Contains(string(b), "<Code>NotImplemented</Code>") {
		t.Errorf("got %d %s", resp.StatusCode, b)
	}
}

func TestHealth(t *testing.T) {
	cfg, _ := gateway(t)
	resp, err := http.Get(aws.ToString(cfg.BaseEndpoint) + awsapi.HealthPath) //nolint:noctx // a test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	for _, want := range []string{`"rds":"running"`, `"s3":"running"`, `"sts":"running"`, `"kafka":"running"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("health %s lacks %s", b, want)
		}
	}
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var api smithy.APIError
	if !errors.As(err, &api) || api.ErrorCode() != code {
		t.Errorf("got %v, want error %s", err, code)
	}
}
