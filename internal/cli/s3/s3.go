package s3

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/spf13/cobra"
)

// NewS3Cmd creates the `tarn s3` command group.
func NewS3Cmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "s3",
		Short: "Manage S3 buckets and objects",
		Long:  "Create, list, upload, download, and delete S3 buckets and objects on your local Tarn instance.",
	}
	cmd.AddCommand(newMBCmd(), newRBCmd(), newLsCmd(), newCpCmd(), newGetCmd(), newRmCmd())
	return cmd
}

func s3URL(endpoint, path string) string { return fmt.Sprintf("%s/_s3/%s", endpoint, path) }

func newMBCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:     "mb",
		Short:   "Make a new S3 bucket",
		Example: `  tarn s3 mb --name my-bucket`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if _, _, err := common.Do(ep, http.MethodPut, s3URL(ep, name), "", nil, "", http.StatusOK); err != nil {
				return err
			}
			fmt.Printf("Bucket created: s3://%s\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Bucket name (required)")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newRBCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:     "rb",
		Short:   "Remove an S3 bucket",
		Example: `  tarn s3 rb --name my-bucket`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if _, _, err := common.Do(ep, http.MethodDelete, s3URL(ep, name), "", nil, "", http.StatusNoContent, http.StatusOK); err != nil {
				return err
			}
			fmt.Printf("Bucket removed: s3://%s\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Bucket name (required)")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newLsCmd() *cobra.Command {
	var bucket string
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List buckets or objects in a bucket",
		Example: `  tarn s3 ls
  tarn s3 ls --bucket my-bucket`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if bucket == "" {
				body, _, err := common.Do(ep, http.MethodGet, s3URL(ep, ""), "", nil, "", http.StatusOK)
				if err != nil {
					return err
				}
				var res struct {
					XMLName xml.Name `xml:"ListAllMyBucketsResult"`
					Buckets []struct {
						Name         string `xml:"Name"`
						CreationDate string `xml:"CreationDate"`
					} `xml:"Buckets>Bucket"`
				}
				if err := xml.Unmarshal(body, &res); err != nil {
					return fmt.Errorf("failed to parse response: %w", err)
				}
				if len(res.Buckets) == 0 {
					fmt.Println("No buckets found.")
					return nil
				}
				for _, b := range res.Buckets {
					fmt.Printf("%s  s3://%s\n", b.CreationDate, b.Name)
				}
				return nil
			}
			body, _, err := common.Do(ep, http.MethodGet, s3URL(ep, bucket+"?list-type=2"), "", nil, "", http.StatusOK)
			if err != nil {
				return err
			}
			var res struct {
				XMLName  xml.Name `xml:"ListBucketResult"`
				Contents []struct {
					Key          string `xml:"Key"`
					Size         int64  `xml:"Size"`
					LastModified string `xml:"LastModified"`
				} `xml:"Contents"`
			}
			if err := xml.Unmarshal(body, &res); err != nil {
				return fmt.Errorf("failed to parse response: %w", err)
			}
			if len(res.Contents) == 0 {
				fmt.Println("No objects found.")
				return nil
			}
			for _, obj := range res.Contents {
				fmt.Printf("%s  %10d  %s\n", obj.LastModified, obj.Size, obj.Key)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&bucket, "bucket", "", "Bucket name (omit to list all buckets)")
	return cmd
}

func newCpCmd() *cobra.Command {
	var bucket, key, file string
	cmd := &cobra.Command{
		Use:     "cp",
		Short:   "Upload a file to S3",
		Example: `  tarn s3 cp --bucket my-bucket --key hello.txt --file ./hello.txt`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			f, err := os.Open(file)
			if err != nil {
				return fmt.Errorf("open file: %w", err)
			}
			defer f.Close()
			if _, _, err := common.Do(ep, http.MethodPut, s3URL(ep, bucket+"/"+key), "", f, "", http.StatusOK); err != nil {
				return err
			}
			fmt.Printf("Uploaded: s3://%s/%s\n", bucket, key)
			return nil
		},
	}
	cmd.Flags().StringVar(&bucket, "bucket", "", "Bucket name (required)")
	cmd.Flags().StringVar(&key, "key", "", "Object key (required)")
	cmd.Flags().StringVar(&file, "file", "", "Local file path (required)")
	common.MarkRequired(cmd, "bucket", "key", "file")
	return cmd
}

func newGetCmd() *cobra.Command {
	var bucket, key, output string
	cmd := &cobra.Command{
		Use:     "get",
		Short:   "Download an object from S3",
		Example: `  tarn s3 get --bucket my-bucket --key hello.txt --output ./hello.txt`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			resp, err := common.DoRequest(ep, http.MethodGet, s3URL(ep, bucket+"/"+key), "", nil, "")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				return fmt.Errorf("error (%d): %s", resp.StatusCode, string(body))
			}
			if output == "" {
				output = filepath.Base(key)
			}
			f, err := os.Create(output)
			if err != nil {
				return fmt.Errorf("create file: %w", err)
			}
			defer f.Close()
			n, err := io.Copy(f, resp.Body)
			if err != nil {
				return fmt.Errorf("write file: %w", err)
			}
			fmt.Printf("Downloaded: %s (%d bytes)\n", output, n)
			return nil
		},
	}
	cmd.Flags().StringVar(&bucket, "bucket", "", "Bucket name (required)")
	cmd.Flags().StringVar(&key, "key", "", "Object key (required)")
	cmd.Flags().StringVar(&output, "output", "", "Output file path (default: basename of key)")
	common.MarkRequired(cmd, "bucket", "key")
	return cmd
}

func newRmCmd() *cobra.Command {
	var bucket, key string
	cmd := &cobra.Command{
		Use:     "rm",
		Short:   "Delete an object from S3",
		Example: `  tarn s3 rm --bucket my-bucket --key hello.txt`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if _, _, err := common.Do(ep, http.MethodDelete, s3URL(ep, bucket+"/"+key), "", nil, "", http.StatusNoContent, http.StatusOK); err != nil {
				return err
			}
			fmt.Printf("Deleted: s3://%s/%s\n", bucket, key)
			return nil
		},
	}
	cmd.Flags().StringVar(&bucket, "bucket", "", "Bucket name (required)")
	cmd.Flags().StringVar(&key, "key", "", "Object key (required)")
	common.MarkRequired(cmd, "bucket", "key")
	return cmd
}
