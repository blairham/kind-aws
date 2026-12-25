// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"slices"
	"testing"
)

// weed shell's output, as SeaweedFS 4.57 printed it, for creating a bucket
// that exists, one that is new and then listing.
const shellOutput = "create bucket under /buckets\n" +
	"error: bucket orders already exists\n" +
	"create bucket under /buckets\n" +
	"created bucket invoices\n" +
	"  orders\tsize:0\tlogical:0\tchunk:0\n" +
	"  invoices\tsize:0\tlogical:0\tchunk:0\n"

func TestBucketScriptCreatesThenLists(t *testing.T) {
	got := bucketScript([]string{"orders", "invoices"})
	want := "s3.bucket.create -name orders\ns3.bucket.create -name invoices\ns3.bucket.list\n"
	if got != want {
		t.Errorf("script = %q, want %q", got, want)
	}
}

// Only the listing says a bucket exists: a create's own messages, an error
// naming the bucket included, do not.
func TestMissingBucketsReadsOnlyTheListing(t *testing.T) {
	if got := missingBuckets(shellOutput, []string{"orders", "invoices"}); len(got) != 0 {
		t.Errorf("missing = %v, want none", got)
	}
	if got := missingBuckets(shellOutput, []string{"orders", "audit"}); !slices.Equal(got, []string{"audit"}) {
		t.Errorf("missing = %v, want [audit]", got)
	}
	// The shell could not reach its master: nothing was listed.
	unreachable := "cannot connect to master localhost:9333 within 30s\nerror: bucket orders already exists\n"
	if got := missingBuckets(unreachable, []string{"orders"}); !slices.Equal(got, []string{"orders"}) {
		t.Errorf("missing = %v, want [orders]", got)
	}
}
