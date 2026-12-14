package stepfunctions

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/spf13/cobra"
)

// NewStepFunctionsCmd creates the `tarn stepfunctions` command group.
func NewStepFunctionsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "stepfunctions",
		Aliases: []string{"sfn"},
		Short:   "Manage Step Functions state machines and executions",
		Long:    "Create, list, describe, and delete Step Functions state machines, and start, inspect, and stop executions on your local Tarn instance.",
	}
	cmd.AddCommand(
		newCreateCmd(), newListCmd(), newDescribeCmd(), newDeleteCmd(),
		newStartCmd(), newExecutionsCmd(), newExecutionCmd(), newHistoryCmd(), newStopCmd(),
	)
	return cmd
}

func formatEpoch(v any) string {
	f, ok := v.(float64)
	if !ok || f == 0 {
		return "-"
	}
	sec := int64(f)
	return time.Unix(sec, int64((f-float64(sec))*1e9)).Format("2006-01-02 15:04:05 MST")
}

func sfnRequest(cmd *cobra.Command, action string, body any) (map[string]any, error) {
	acct := ""
	if m, ok := body.(map[string]any); ok {
		for _, k := range []string{"executionArn", "stateMachineArn"} {
			if v, ok := m[k].(string); ok {
				if acct = common.AccountFromARN(v); acct != "" {
					break
				}
			}
		}
	}
	return common.PostJSONRPC(common.Endpoint(cmd), "application/x-amz-json-1.0", "AWSStepFunctions."+action, acct, body)
}

func newCreateCmd() *cobra.Command {
	var name, definition, definitionFile, roleArn, smType, tags string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new state machine",
		Example: `  tarn stepfunctions create --name my-machine --definition '{"Comment":"hello","StartAt":"Done","States":{"Done":{"Type":"Succeed"}}}'
  tarn sfn create --name my-machine --definition-file ./asl.json --role-arn arn:aws:iam::000000000000:role/StepRole --type STANDARD`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if definition == "" && definitionFile == "" {
				return fmt.Errorf("one of --definition or --definition-file is required")
			}
			if definition != "" && definitionFile != "" {
				return fmt.Errorf("--definition and --definition-file are mutually exclusive")
			}
			if definitionFile != "" {
				data, err := os.ReadFile(definitionFile)
				if err != nil {
					return fmt.Errorf("reading --definition-file: %w", err)
				}
				definition = string(data)
			}
			body := map[string]any{"name": name, "definition": definition, "type": smType}
			if roleArn != "" {
				body["roleArn"] = roleArn
			}
			if tags != "" {
				tagMap, err := common.ParseTagMap(tags)
				if err != nil {
					return err
				}
				if len(tagMap) > 0 {
					body["tags"] = tagMap
				}
			}
			res, err := sfnRequest(cmd, "CreateStateMachine", body)
			if err != nil {
				return err
			}
			fmt.Printf("State machine created:\n  ARN:          %s\n  CreationDate: %s\n",
				common.MapString(res, "stateMachineArn"), formatEpoch(res["creationDate"]))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "State machine name (required)")
	f.StringVar(&definition, "definition", "", "ASL definition JSON (inline)")
	f.StringVar(&definitionFile, "definition-file", "", "Path to ASL definition JSON file")
	f.StringVar(&roleArn, "role-arn", "", "IAM role ARN for the state machine")
	f.StringVar(&smType, "type", "STANDARD", "State machine type (STANDARD or EXPRESS)")
	f.StringVar(&tags, "tags", "", "Comma-separated tags in KEY=VALUE form")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List all state machines",
		Example: `  tarn stepfunctions list`,
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := sfnRequest(cmd, "ListStateMachines", map[string]string{})
			if err != nil {
				return err
			}
			items, _ := res["stateMachines"].([]any)
			if len(items) == 0 {
				fmt.Println("No state machines found.")
				return nil
			}
			fmt.Printf("%-30s %-10s %-60s %s\n%-30s %-10s %-60s %s\n",
				"NAME", "TYPE", "ARN", "CREATION DATE", "----", "----", "---", "-------------")
			for _, item := range items {
				if m, ok := item.(map[string]any); ok {
					fmt.Printf("%-30s %-10s %-60s %s\n",
						common.MapString(m, "name"), common.MapString(m, "type"),
						common.MapString(m, "stateMachineArn"), formatEpoch(m["creationDate"]))
				}
			}
			fmt.Printf("\nTotal: %d state machine(s)\n", len(items))
			return nil
		},
	}
}

func newDescribeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "describe <stateMachineArn>",
		Short: "Describe a state machine",
		Example: `  tarn stepfunctions describe arn:aws:states:us-east-1:000000000000:stateMachine:my-machine
  tarn sfn describe arn:aws:states:us-east-1:000000000000:stateMachine:my-machine`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := sfnRequest(cmd, "DescribeStateMachine", map[string]any{"stateMachineArn": args[0]})
			if err != nil {
				return err
			}
			fmt.Printf("Name:            %s\nARN:             %s\nStatus:          %s\nType:            %s\nRoleArn:         %s\nCreationDate:    %s\n",
				common.MapString(res, "name"), common.MapString(res, "stateMachineArn"),
				common.MapString(res, "status"), common.MapString(res, "type"),
				common.MapString(res, "roleArn"), formatEpoch(res["creationDate"]))
			if defRaw := common.MapString(res, "definition"); defRaw != "" {
				var pretty any
				if json.Unmarshal([]byte(defRaw), &pretty) == nil {
					b, _ := json.MarshalIndent(pretty, "", "  ")
					fmt.Printf("Definition:\n%s\n", b)
				} else {
					fmt.Printf("Definition:\n%s\n", defRaw)
				}
			}
			return nil
		},
	}
}

func newDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <stateMachineArn>",
		Short: "Delete a state machine",
		Example: `  tarn stepfunctions delete arn:aws:states:us-east-1:000000000000:stateMachine:my-machine
  tarn sfn delete arn:aws:states:us-east-1:000000000000:stateMachine:my-machine`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := sfnRequest(cmd, "DeleteStateMachine", map[string]any{"stateMachineArn": args[0]}); err != nil {
				return err
			}
			fmt.Printf("State machine deleted: %s\n", args[0])
			return nil
		},
	}
}

func newStartCmd() *cobra.Command {
	var stateMachineArn, name, input string
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start a state machine execution",
		Example: `  tarn stepfunctions start --state-machine-arn arn:aws:states:us-east-1:000000000000:stateMachine:my-machine
  tarn sfn start --state-machine-arn arn:aws:states:us-east-1:000000000000:stateMachine:my-machine --name my-exec --input '{"key":"value"}'`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if input == "" {
				input = "{}"
			}
			body := map[string]any{"stateMachineArn": stateMachineArn, "input": input}
			if name != "" {
				body["name"] = name
			}
			res, err := sfnRequest(cmd, "StartExecution", body)
			if err != nil {
				return err
			}
			fmt.Printf("Execution started:\n  ExecutionArn: %s\n  StartDate:    %s\n",
				common.MapString(res, "executionArn"), formatEpoch(res["startDate"]))
			return nil
		},
	}
	cmd.Flags().StringVar(&stateMachineArn, "state-machine-arn", "", "State machine ARN (required)")
	cmd.Flags().StringVar(&name, "name", "", "Execution name (optional)")
	cmd.Flags().StringVar(&input, "input", "", "Execution input as JSON (default: {})")
	common.MarkRequired(cmd, "state-machine-arn")
	return cmd
}

func newExecutionsCmd() *cobra.Command {
	var stateMachineArn, statusFilter string
	cmd := &cobra.Command{
		Use:   "executions",
		Short: "List executions for a state machine",
		Example: `  tarn stepfunctions executions --state-machine-arn arn:aws:states:us-east-1:000000000000:stateMachine:my-machine
  tarn sfn executions --state-machine-arn arn:aws:states:us-east-1:000000000000:stateMachine:my-machine --status RUNNING`,
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{}
			if stateMachineArn != "" {
				body["stateMachineArn"] = stateMachineArn
			}
			if statusFilter != "" {
				body["statusFilter"] = statusFilter
			}
			res, err := sfnRequest(cmd, "ListExecutions", body)
			if err != nil {
				return err
			}
			items, _ := res["executions"].([]any)
			if len(items) == 0 {
				fmt.Println("No executions found.")
				return nil
			}
			fmt.Printf("%-30s %-10s %-60s %s\n%-30s %-10s %-60s %s\n",
				"NAME", "STATUS", "EXECUTION ARN", "START DATE", "----", "------", "-------------", "----------")
			for _, item := range items {
				if e, ok := item.(map[string]any); ok {
					fmt.Printf("%-30s %-10s %-60s %s\n",
						common.MapString(e, "name"), common.MapString(e, "status"),
						common.MapString(e, "executionArn"), formatEpoch(e["startDate"]))
				}
			}
			fmt.Printf("\nTotal: %d execution(s)\n", len(items))
			return nil
		},
	}
	cmd.Flags().StringVar(&stateMachineArn, "state-machine-arn", "", "Filter by state machine ARN")
	cmd.Flags().StringVar(&statusFilter, "status", "", "Filter by status (RUNNING, SUCCEEDED, FAILED, TIMED_OUT, ABORTED)")
	return cmd
}

func newExecutionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "execution <executionArn>",
		Short: "Describe an execution",
		Example: `  tarn stepfunctions execution arn:aws:states:us-east-1:000000000000:execution:my-machine:my-exec
  tarn sfn execution arn:aws:states:us-east-1:000000000000:execution:my-machine:my-exec`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := sfnRequest(cmd, "DescribeExecution", map[string]any{"executionArn": args[0]})
			if err != nil {
				return err
			}
			fmt.Printf("ExecutionArn:    %s\nName:            %s\nStatus:          %s\nStateMachineArn: %s\nStartDate:       %s\nStopDate:        %s\nInput:           %s\nOutput:          %s\n",
				common.MapString(res, "executionArn"), common.MapString(res, "name"),
				common.MapString(res, "status"), common.MapString(res, "stateMachineArn"),
				formatEpoch(res["startDate"]), formatEpoch(res["stopDate"]),
				common.MapString(res, "input"), common.MapString(res, "output"))
			return nil
		},
	}
}

func newHistoryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "history <executionArn>",
		Short: "Get the event history of an execution",
		Example: `  tarn stepfunctions history arn:aws:states:us-east-1:000000000000:execution:my-machine:my-exec
  tarn sfn history arn:aws:states:us-east-1:000000000000:execution:my-machine:my-exec`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := sfnRequest(cmd, "GetExecutionHistory", map[string]any{"executionArn": args[0]})
			if err != nil {
				return err
			}
			items, _ := res["events"].([]any)
			if len(items) == 0 {
				fmt.Println("No events found.")
				return nil
			}
			fmt.Printf("%-6s %-40s %s\n%-6s %-40s %s\n", "ID", "TYPE", "TIMESTAMP", "--", "----", "---------")
			for _, item := range items {
				if e, ok := item.(map[string]any); ok {
					fmt.Printf("%-6s %-40s %s\n",
						common.MapString(e, "id"), common.MapString(e, "type"), formatEpoch(e["timestamp"]))
				}
			}
			fmt.Printf("\nTotal: %d event(s)\n", len(items))
			return nil
		},
	}
}

func newStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop <executionArn>",
		Short: "Stop a running execution",
		Example: `  tarn stepfunctions stop arn:aws:states:us-east-1:000000000000:execution:my-machine:my-exec
  tarn sfn stop arn:aws:states:us-east-1:000000000000:execution:my-machine:my-exec`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := sfnRequest(cmd, "StopExecution", map[string]any{"executionArn": args[0]}); err != nil {
				return err
			}
			fmt.Printf("Execution stopped: %s\n", args[0])
			return nil
		},
	}
}
