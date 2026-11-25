package app

import (
	"errors"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

// readUsageRecords is the record read of readTranscriptUsage. Tests replace it to race a
// rewrite of the transcript; production always reads the file read-only.
var readUsageRecords = transcript.ReadCompleteRecordsFile

// readTranscriptUsage returns the usage of the transcript of config, the same summary a scan of
// its store counts, without opening that store: it never recovers or repairs the transcript,
// cleans staging, or writes the usage cache. It counts the complete records up to the size the
// transcript had when the read began; a record still being appended is not counted yet. A read
// that raced a rewrite of the transcript is repeated once from a fresh cache and baseline; a
// second change is returned as transcript.ErrTranscriptChanged.
func readTranscriptUsage(config sessionfs.SessionConfig) (webui.UsageSummary, error) {
	usage, err := readTranscriptUsageOnce(config)
	if errors.Is(err, transcript.ErrTranscriptChanged) {
		usage, err = readTranscriptUsageOnce(config)
	}
	return usage, err
}

func readTranscriptUsageOnce(config sessionfs.SessionConfig) (webui.UsageSummary, error) {
	observed, err := observeTranscript(config.MessagesPath)
	if err != nil {
		return webui.UsageSummary{}, err
	}
	start := loadUsageStart(config, observed, readUsageBaselineMatch)
	account, err := accountUsage(config, start, func(from int64, visit func(int64, []byte) error) error {
		if !observed.existed {
			return nil
		}
		_, err := readUsageRecords(config.MessagesPath, from, observed.stat.Size, visit)
		return err
	})
	if err != nil {
		if raced := observed.replaced(err); raced != nil {
			return webui.UsageSummary{}, raced
		}
		return webui.UsageSummary{}, err
	}
	if _, _, err := observed.unchanged(); err != nil {
		return webui.UsageSummary{}, err
	}
	return account.usage, nil
}

// readUsageBaselineMatch is the newest baseline entry that matches the transcript. An unreadable
// baseline matches nothing, as in a store's scan.
func readUsageBaselineMatch(config sessionfs.SessionConfig, stat fileStat) (usageBaselineEntry, bool) {
	entries, err := matchUsageBaselineEntries(config, stat, 1)
	if err != nil || len(entries) == 0 {
		return usageBaselineEntry{}, false
	}
	return entries[0], true
}
