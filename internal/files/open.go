package files

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
)

var (
	s3RegionRe = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	s3BucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
)

// At opens the store the entry function is given in NSHC_FILES:
// "dir:<path>" or "s3:<region>/<bucket>".
func At(ctx context.Context, place string) (Store, error) {
	kind, rest, _ := strings.Cut(place, ":")
	switch kind {
	case "dir":
		if strings.TrimSpace(rest) == "" {
			break
		}
		return NewDir(rest)
	case "s3":
		region, bucket, ok := strings.Cut(rest, "/")
		if !ok || !s3RegionRe.MatchString(region) || !s3BucketRe.MatchString(bucket) {
			break
		}
		cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
		if err != nil {
			return nil, err
		}
		return AmazonS3(region, bucket, cfg.Credentials), nil
	}
	return nil, fmt.Errorf("%q names no place for files (dir:<path> or s3:<region>/<bucket>)", place)
}
