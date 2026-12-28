package uploader

import (
	"context"
	"fmt"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Options configures the R2 (S3-compatible) uploader.
type Options struct {
	EndpointURL     string
	Bucket          string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
}

// R2Uploader uploads backup archives to Cloudflare R2 using PUT/multipart upload only.
// No LIST, HEAD, GET, or DELETE operations are implemented.
type R2Uploader struct {
	bucket   string
	uploader *transfermanager.Client
}

// New creates an R2Uploader configured for the given endpoint and credentials.
func New(ctx context.Context, opts Options) (*R2Uploader, error) {
	region := opts.Region
	if region == "" {
		region = "auto"
	}

	awsCfg, err := awsconfig.LoadDefaultConfig(
		ctx,
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(opts.AccessKeyID, opts.SecretAccessKey, ""),
		),
		awsconfig.WithRequestChecksumCalculation(aws.RequestChecksumCalculationWhenRequired),
		awsconfig.WithResponseChecksumValidation(aws.ResponseChecksumValidationWhenRequired),
	)
	if err != nil {
		return nil, fmt.Errorf("load AWS config for R2: %w", err)
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(opts.EndpointURL)
		o.UsePathStyle = true
	})

	return &R2Uploader{
		bucket:   opts.Bucket,
		uploader: transfermanager.New(client),
	}, nil
}

// Upload uploads the local file at filePath to s3://<bucket>/<key>.
func (u *R2Uploader) Upload(ctx context.Context, key, filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open archive %s for upload: %w", filePath, err)
	}
	defer f.Close()

	_, err = u.uploader.UploadObject(ctx, &transfermanager.UploadObjectInput{
		Bucket:      aws.String(u.bucket),
		Key:         aws.String(key),
		Body:        f,
		ContentType: aws.String("application/zstd"),
	})
	if err != nil {
		return fmt.Errorf("upload s3://%s/%s: %w", u.bucket, key, err)
	}
	return nil
}
