package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}

func check(name string, good bool) {
	if !good {
		log.Fatalf("  FAIL  %s", name)
	}
	fmt.Println("  ok   ", name)
}

func main() {
	ctx := context.Background()
	c := s3.NewFromConfig(must(config.LoadDefaultConfig(ctx)), func(o *s3.Options) {
		o.UsePathStyle = true
		o.DisableLogOutputChecksumValidationSkipped = true
	})
	bucket := aws.String("gosdk")
	must(c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: bucket}))

	for _, alg := range []types.ChecksumAlgorithm{"CRC32", "CRC32C", "CRC64NVME", "SHA1", "SHA256"} {
		must(c.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: aws.String("a/" + string(alg)),
			Body: strings.NewReader("0123456789"), ChecksumAlgorithm: alg}))
		got := must(c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: aws.String("a/" + string(alg)), ChecksumMode: "ENABLED"}))
		if string(must(io.ReadAll(got.Body))) != "0123456789" {
			log.Fatalf("%s: wrong body", alg)
		}
	}
	check("put and get with all five checksum algorithms", true)

	key := aws.String("a/CRC32")
	part := must(c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: key, Range: aws.String("bytes=2-4")}))
	check("range", string(must(io.ReadAll(part.Body))) == "234" && *part.ContentRange == "bytes 2-4/10")
	head := must(c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key}))
	check("head", *head.ContentLength == 10 && *head.ETag == `"781e5e245d69b566979b86e28d23f2c7"`)

	seen, pages := 0, s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: aws.String("a/"), MaxKeys: aws.Int32(2)})
	for pages.HasMorePages() {
		seen += len(must(pages.NextPage(ctx)).Contents)
	}
	check("paginator", seen == 5)

	must(c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: key}))
	_, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: key})
	var missing *types.NoSuchKey
	check("delete, then NoSuchKey", errors.As(err, &missing))
}
