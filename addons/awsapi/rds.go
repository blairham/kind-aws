// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package awsapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/blairham/kind-aws/addons/config"
)

// rdsXMLNS is RDS's API version's namespace (query protocol, 2014-10-31).
const rdsXMLNS = "http://rds.amazonaws.com/doc/2014-10-31/"

// rdsInstanceClass is what every instance reports: the stand-in has no
// size, and this is the smallest class every engine offers.
const rdsInstanceClass = "db.t3.micro"

// rdsService is RDS's API over the RDS stand-ins.
type rdsService struct{}

func (rdsService) serve(w http.ResponseWriter, r *http.Request, f *config.File, region string) {
	p, err := queryParams(r)
	if err != nil {
		writeQueryError(w, rdsXMLNS, http.StatusBadRequest, "MalformedQueryString", err.Error())
		return
	}
	switch action := p.Get("Action"); action {
	case "DescribeDBInstances":
		id := p.Get("DBInstanceIdentifier")
		out := []dbInstance{}
		for _, db := range f.RDS {
			arn := rdsARN(f, region, db)
			if id == "" || id == db.Identifier() || id == arn {
				out = append(out, newDBInstance(f, region, db))
			}
		}
		if id != "" && len(out) == 0 {
			writeQueryError(w, rdsXMLNS, http.StatusNotFound, "DBInstanceNotFound", "DBInstance "+id+" not found.")
			return
		}
		writeQueryResult(w, rdsXMLNS, action, struct {
			DBInstances []dbInstance `xml:"DBInstances>DBInstance"`
		}{out})
	default:
		unknownAction(w, rdsXMLNS, "rds", action)
	}
}

// dbInstance is RDS's DBInstance, the fields the stand-in has.
type dbInstance struct {
	Endpoint                         *dbEndpoint `xml:"Endpoint,omitempty"`
	DBInstanceIdentifier             string
	DBInstanceArn                    string
	DBInstanceClass                  string
	DBInstanceStatus                 string
	Engine                           string
	EngineVersion                    string
	MasterUsername                   string
	DBName                           string `xml:",omitempty"`
	DbiResourceID                    string `xml:"DbiResourceId,omitempty"`
	AvailabilityZone                 string
	StorageType                      string
	AllocatedStorage                 int
	IAMDatabaseAuthenticationEnabled bool
	MultiAZ                          bool
	PubliclyAccessible               bool
	StorageEncrypted                 bool
}

type dbEndpoint struct {
	Address string
	Port    int32
}

func newDBInstance(f *config.File, region string, db config.RDS) dbInstance {
	return dbInstance{
		Endpoint:                         &dbEndpoint{Address: db.Endpoint, Port: db.Port},
		DBInstanceIdentifier:             db.Identifier(),
		DBInstanceArn:                    rdsARN(f, region, db),
		DBInstanceClass:                  rdsInstanceClass,
		DBInstanceStatus:                 statusAvailable,
		Engine:                           db.Engine,
		EngineVersion:                    db.Version,
		MasterUsername:                   db.MasterUsername,
		DBName:                           db.DBName,
		DbiResourceID:                    db.ResourceID,
		AvailabilityZone:                 region + "a",
		StorageType:                      "gp3",
		AllocatedStorage:                 gibibytes(db.Storage),
		IAMDatabaseAuthenticationEnabled: db.IAMDatabaseAuthenticationEnabled,
	}
}

func rdsARN(f *config.File, region string, db config.RDS) string {
	return "arn:" + config.Partition(region) + ":rds:" + region + ":" + f.AccountID() + ":db:" + db.Identifier()
}

// gibibytes is a Kubernetes quantity in whole GiB, as RDS's
// AllocatedStorage counts it: 20Gi is 20, 1Ti 1024. Anything else is 0.
func gibibytes(q string) int {
	for suffix, mult := range map[string]int{"Gi": 1, "Ti": 1024, "G": 1, "T": 1000} {
		if n, ok := strings.CutSuffix(q, suffix); ok {
			if v, err := strconv.Atoi(n); err == nil {
				return v * mult
			}
		}
	}
	return 0
}

// unknownAction answers an action the stand-in does not implement, as the
// query protocol's InvalidAction, saying it is kind-aws's gap, not AWS's.
func unknownAction(w http.ResponseWriter, xmlns, name, action string) {
	writeQueryError(w, xmlns, http.StatusBadRequest, "InvalidAction",
		"kind-aws's "+name+" API does not implement "+action+" yet")
}
