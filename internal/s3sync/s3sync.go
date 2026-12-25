// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package s3sync talks to the S3 stand-in with its admin keys: creating the
// buckets, and seeding one from a local directory.
package s3sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/kindstack-io/kind-aws/internal/output"
)

// New returns an S3 client for the stand-in at endpoint.
func New(endpoint, region, accessKey, secretKey string) *s3.Client {
	return s3.New(s3.Options{
		Region:       region,
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
	})
}

// EnsureBuckets creates each bucket that does not exist.
func EnsureBuckets(ctx context.Context, c *s3.Client, buckets []string) error {
	for _, b := range buckets {
		_, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(b)})
		var owned *types.BucketAlreadyOwnedByYou
		var exists *types.BucketAlreadyExists
		var api smithy.APIError
		switch {
		case err == nil, errors.As(err, &owned), errors.As(err, &exists):
		case errors.As(err, &api) && (api.ErrorCode() == "BucketAlreadyOwnedByYou" || api.ErrorCode() == "BucketAlreadyExists"):
		default:
			return fmt.Errorf("creating bucket %s: %w", b, err)
		}
	}
	return nil
}

// ParseURL splits s3://bucket/prefix.
func ParseURL(u string) (string, string, error) {
	rest, ok := strings.CutPrefix(u, "s3://")
	if !ok || rest == "" {
		return "", "", fmt.Errorf("%q is not an s3://bucket/prefix URL", u)
	}
	bucket, prefix, _ := strings.Cut(rest, "/")
	return bucket, strings.Trim(prefix, "/"), nil
}

// SyncDir uploads every file under dir to bucket/prefix whose size differs
// from the object already there (or that is missing), with workers uploads
// at once. It reports how many it uploaded and skipped.
func SyncDir(
	ctx context.Context,
	w io.Writer,
	c *s3.Client,
	dir, bucket, prefix string,
	workers int,
) (int, int, error) {
	have, err := listSizes(ctx, c, bucket, prefix)
	if err != nil {
		return 0, 0, err
	}
	u := &uploader{w: w, c: c, bucket: bucket, jobs: make(chan job)}
	for range max(workers, 1) {
		u.wg.Go(func() { u.work(ctx) })
	}
	skipped := 0
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		j, size, err := describe(dir, prefix, p, d)
		if err != nil {
			return err
		}
		if old, ok := have[j.key]; ok && old == size {
			skipped++
			return nil
		}
		select {
		case u.jobs <- j:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	close(u.jobs)
	u.wg.Wait()
	return u.uploaded, skipped, errors.Join(walkErr, u.firstErr)
}

// listSizes is every object's size under prefix.
func listSizes(ctx context.Context, c *s3.Client, bucket, prefix string) (map[string]int64, error) {
	have := map[string]int64{}
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing s3://%s/%s: %w", bucket, prefix, err)
		}
		for _, o := range page.Contents {
			have[aws.ToString(o.Key)] = aws.ToInt64(o.Size)
		}
	}
	return have, nil
}

// describe is the upload for one file: its key under prefix, and its size.
func describe(dir, prefix, p string, d fs.DirEntry) (job, int64, error) {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return job{}, 0, err
	}
	info, err := d.Info()
	if err != nil {
		return job{}, 0, err
	}
	return job{file: p, key: path.Join(prefix, filepath.ToSlash(rel))}, info.Size(), nil
}

type job struct {
	file, key string
}

// uploader runs the upload workers and counts their results.
type uploader struct {
	w        io.Writer
	c        *s3.Client
	jobs     chan job
	firstErr error
	bucket   string
	wg       sync.WaitGroup
	mu       sync.Mutex
	uploaded int
}

func (u *uploader) work(ctx context.Context) {
	for j := range u.jobs {
		err := put(ctx, u.c, u.bucket, j.key, j.file)
		u.mu.Lock()
		switch {
		case err != nil && u.firstErr == nil:
			u.firstErr = err
		case err == nil:
			u.uploaded++
			if u.uploaded%500 == 0 {
				output.Progress(u.w, "  %d uploaded", u.uploaded)
			}
		}
		u.mu.Unlock()
	}
}

func put(ctx context.Context, c *s3.Client, bucket, key, file string) (err error) {
	f, err := os.Open(filepath.Clean(file))
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	_, err = c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key), Body: f, ContentLength: aws.Int64(info.Size()),
	})
	if err != nil {
		return fmt.Errorf("uploading %s: %w", key, err)
	}
	return nil
}
