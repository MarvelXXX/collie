package collie

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const topicUsage = `usage: collie topic ls [--live] [--limit N] [--json]
       collie topic close <topic> [--release-done-oneshots] [--json]
       collie topic reopen <topic> [--json]
       collie topic mv <from> <to> [--force] [--dry-run] [--json]
       collie topic set <to> [--entry ID]... [--worker NAME]... [--timer ID]... [--force] [--dry-run] [--json]

Commands:
  ls [--live]      List topics (use --live for the objective open/active recall list
                   covering unclosed 14d topics, 7d pending cards, active workers/timers,
                   pinned topics, and open memory/tasks/*.md).
  close <topic>    Archive a finished topic (auto-reopens on new messages, active workers,
                   or waiting timers; refuses topics with live workers/timers; never edits tasks/).
                   --release-done-oneshots first losslessly stops quiescent reported-done oneshots.
  reopen <topic>   Remove a topic from closed_topics so it returns to active views.
  mv <from> <to>   Rename or merge topics across history, workers, timers, pins, and closed state
                   (requires --force to overwrite existing topics).
  set <to> ...     Assign untagged entries, workers, or timers into a topic (requires --force
                   to overwrite items that already have an explicit topic).

Topic names containing spaces must be quoted. ID flags accept comma-separated lists.
`

func cliTopic(args []string) error {
	return runTopicCLI(args, cliCall, os.Stdout, os.Stderr)
}

func runTopicCLI(args []string, call cliAPICaller, out, errOut io.Writer) error {
	if len(args) == 0 || isCLIHelpToken(args[0]) {
		_, err := fmt.Fprint(out, topicUsage)
		return err
	}
	cmd := args[0]
	fs := flag.NewFlagSet("topic "+cmd, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, topicUsage) }
	asJSON := fs.Bool("json", false, "output raw JSON")
	releaseDoneOneShots := false
	valueFlags := map[string]bool{}
	boolFlags := map[string]bool{"json": true, "h": true, "help": true}
	var req topicOrganizeRequest
	limit := defaultTopicLimit
	liveOnly := false
	force := false
	positionalCount := 0
	switch cmd {
	case "ls":
		fs.IntVar(&limit, "limit", defaultTopicLimit, "maximum number of topics")
		fs.BoolVar(&liveOnly, "live", false, "list objective live/unclosed items for recall")
		valueFlags["limit"] = true
		boolFlags["live"] = true
	case "close", "reopen":
		positionalCount = 1
		if cmd == "close" {
			fs.BoolVar(&releaseDoneOneShots, "release-done-oneshots", false,
				"losslessly stop quiescent reported-done oneshot workers in the topic before closing")
			boolFlags["release-done-oneshots"] = true
		}
	case "mv", "set":
		positionalCount = 2
		fs.BoolVar(&req.DryRun, "dry-run", false, "preview changes")
		fs.BoolVar(&force, "force", false, "allow overwriting existing explicit topics")
		boolFlags["dry-run"] = true
		boolFlags["force"] = true
		if cmd == "set" {
			positionalCount = 1
			for name, ids := range map[string]*[]string{"entry": &req.Entries, "worker": &req.Workers, "timer": &req.Timers} {
				fs.Func(name, "comma-separated IDs (repeatable)", func(value string) error {
					*ids = append(*ids, strings.Split(value, ",")...)
					return nil
				})
				valueFlags[name] = true
			}
		}
	default:
		return fmt.Errorf("unknown topic command %q (supported: ls, close, reopen, mv, set)", cmd)
	}
	args = args[1:]
	var literal []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, literal = args[:i], args[i+1:]
	}
	if err := fs.Parse(reorderKnownFlagsFirst(args, valueFlags, boolFlags)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	for _, arg := range fs.Args() {
		if strings.HasPrefix(arg, "-") {
			return fmt.Errorf("unexpected flag %q (use -- before literal topic names)", arg)
		}
	}
	positional := append(fs.Args(), literal...)
	if len(positional) != positionalCount {
		return errors.New(strings.TrimSpace(topicUsage))
	}
	if cmd == "ls" {
		if limit < 1 {
			return errors.New("--limit must be positive")
		}
		q := "?limit=" + strconv.Itoa(limit)
		if liveOnly {
			q += "&live=1"
		}
		raw, err := call(http.MethodGet, topicListPath+q, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return writeCLIJSONLine(out, raw)
		}
		if liveOnly {
			var result topicLiveResult
			if err := json.Unmarshal(raw, &result); err != nil {
				return fmt.Errorf("decode live topics response: %w", err)
			}
			return printLiveTopicList(out, result)
		}
		var result topicListResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return fmt.Errorf("decode topics response: %w", err)
		}
		return printTopicList(out, result.Topics)
	}
	if cmd == "close" || cmd == "reopen" {
		wantClosed := cmd == "close"
		raw, err := call(http.MethodPost, topicClosePath, topicCloseRequest{
			Topic:               positional[0],
			Closed:              &wantClosed,
			ReleaseDoneOneShots: wantClosed && releaseDoneOneShots,
		})
		if err != nil {
			return err
		}
		if *asJSON {
			return writeCLIJSONLine(out, raw)
		}
		var result topicCloseResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return fmt.Errorf("decode topic close response: %w", err)
		}
		if wantClosed {
			at := ""
			if result.EntryID != "" {
				at = " (at " + result.EntryID + ")"
			}
			if len(result.ReleasedWorkers) > 0 {
				fmt.Fprintf(out, "Released %d done oneshot worker(s) losslessly: %s\n",
					len(result.ReleasedWorkers), strings.Join(result.ReleasedWorkers, ", "))
			}
			if !result.Changed {
				_, err = fmt.Fprintf(out, "Topic %q is already closed%s\n", result.Topic, at)
				return err
			}
			_, err = fmt.Fprintf(out, "Closed topic %q%s\n", result.Topic, at)
			return err
		}
		if !result.Changed {
			_, err = fmt.Fprintf(out, "Topic %q is already open\n", result.Topic)
			return err
		}
		_, err = fmt.Fprintf(out, "Reopened topic %q\n", result.Topic)
		return err
	}
	if cmd == "mv" {
		req.From, req.To = positional[0], positional[1]
	} else {
		req.To = positional[0]
	}
	req.RejectOverwrite = !force
	if err := req.validate(); err != nil {
		return err
	}
	raw, err := call(http.MethodPost, topicOrganizePath, req)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeCLIJSONLine(out, raw)
	}
	var result topicOrganizeResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("decode topic organization response: %w", err)
	}
	if result.Warning != "" {
		fmt.Fprintln(errOut, result.Warning)
	}
	action := "Updated"
	if result.DryRun {
		action = "Would update"
	}
	_, err = fmt.Fprintf(out, "%s %d entries, %d workers, %d timers to %q (pin moved: %t)\n",
		action, result.Entries, result.Workers, result.Timers, result.To, result.Pinned)
	return err
}

func printTopicList(out io.Writer, topics []topicSummary) error {
	if len(topics) == 0 {
		_, err := fmt.Fprintln(out, "No topics.")
		return err
	}
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "TOPIC\tENTRIES\tWORKERS\tTIMERS\tPINNED\tCLOSED\tLAST ACTIVE")
	for _, row := range topics {
		topic, at := strconv.Quote(row.Topic), "-"
		if row.Topic == "" {
			topic = "(uncategorized)"
		}
		if row.LastAt != nil {
			at = row.LastAt.Format(time.RFC3339)
		}
		fmt.Fprintf(table, "%s\t%d\t%d\t%d\t%t\t%t\t%s\n", topic, row.Entries, row.Workers, row.Timers, row.Pinned, row.Closed, at)
	}
	return table.Flush()
}

func printLiveTopicList(out io.Writer, res topicLiveResult) error {
	if len(res.Live) == 0 && len(res.UnlinkedTasks) == 0 {
		_, err := fmt.Fprintln(out, "No live topics or open tasks.")
		return err
	}
	if len(res.Live) > 0 {
		table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "TOPIC\tREF\tSIGNALS\tLAST ACTIVE\tPREVIEW")
		for _, row := range res.Live {
			title := firstNonEmpty(row.Topic, row.Title, "(uncategorized)")
			ref := "-"
			if fid := firstNonEmpty(row.FocusID, row.LatestID, row.RootID); fid != "" {
				ref = "#" + fid
			}
			sigs := strings.Join(row.Signals, ",")
			if row.TaskID != "" {
				if row.TaskProgress != "" {
					sigs += " [" + row.TaskID + " " + row.TaskProgress + "]"
				} else {
					sigs += " [" + row.TaskID + "]"
				}
			}
			at := "-"
			if row.LatestAt != nil {
				at = row.LatestAt.Format(time.RFC3339)
			}
			preview := clip(oneLine(row.Preview), 60)
			if preview == "" {
				preview = "-"
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", strconv.Quote(title), ref, sigs, at, preview)
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}
	if len(res.UnlinkedTasks) > 0 {
		if len(res.Live) > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintf(out, "Unlinked open tasks (%d):\n", len(res.UnlinkedTasks))
		for _, tk := range res.UnlinkedTasks {
			prog := ""
			if tk.Progress != "" {
				prog = " (" + tk.Progress + ")"
			}
			title := firstNonEmpty(tk.Title, tk.TaskID)
			fmt.Fprintf(out, "  - %s%s  %s\n", tk.File, prog, title)
		}
	}
	return nil
}
