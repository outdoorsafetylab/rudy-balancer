package healthcheck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"service/dao"
	"service/log"
	"service/mirror"
	"service/model"
	"sync"
	"time"

	"github.com/spf13/viper"
)

func CheckMirrorSites(cfg *viper.Viper, ctx context.Context) error {
	dao := &dao.SiteDao{Context: ctx}
	sites, err := mirror.Sites()
	if err != nil {
		return fmt.Errorf("failed to get sites: %w", err)
	}

	client := &http.Client{
		Timeout: time.Duration(cfg.GetInt("healthcheck.timeout_sec")) * time.Second,
	}

	checkSites(client, sites, retryDelay)

	err = dao.Update(sites)
	if err != nil {
		return fmt.Errorf("failed to update sites: %w", err)
	}

	return nil
}

// retryDelay is how long a failed check waits before it is tried again.
const retryDelay = 3 * time.Second

// maxFailedRetries is how many retries may fail on one site before its
// remaining files are no longer retried.
const maxFailedRetries = 3

// checkSites checks the sites side by side: one that does not answer holds up
// only itself, so a run with a dead site still ends well within the job's time
// limit and writes what it found.
func checkSites(client *http.Client, sites []*model.Site, delay time.Duration) {
	var wg sync.WaitGroup
	for _, site := range sites {
		wg.Add(1)
		go func(site *model.Site) {
			defer wg.Done()
			checkSite(client, site, delay)
		}(site)
	}
	wg.Wait()
}

// maxUnanswered is how many files in a row may get no answer at all (a
// timeout, a refused connection) before a site is taken as unreachable and its
// remaining files are marked bad without being asked. Each such file costs the
// full timeout, so a dead site would otherwise take one per file. An HTTP
// answer, an error status included, starts the count again: a mirror answering
// 404 for the files it lacks is reachable and its other files are checked.
const maxUnanswered = 3

// unanswered is whether a check got no HTTP answer at all.
func unanswered(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

// checkSite checks each of the site's files. A file that fails is tried once
// more after delay, so a single reset or timeout on an otherwise healthy site
// does not count as an outage. Once maxFailedRetries retries have failed too,
// the site is taken as down and its remaining files are not retried: a dead
// site costs the run a few retries, not one per file, while a file or two
// still missing on a syncing mirror does not stop the retries for the rest.
func checkSite(client *http.Client, site *model.Site, delay time.Duration) {
	failed, silent := 0, 0
	for _, s := range site.Sources {
		if silent >= maxUnanswered {
			s.LastCheck = time.Now()
			s.LastCheckUnix = s.LastCheck.Unix()
			s.Status = model.BAD
			s.Error = fmt.Errorf("not checked: %s answered none of the last %d files", site.Name, maxUnanswered)
			s.CORS = false
			continue
		}
		log.Debugf("Checking source: %s", s.URL)
		err := s.Check(client)
		answered := !unanswered(err) // by any try of this file
		if err != nil && failed < maxFailedRetries {
			log.Debugf("%s => %v, retrying", s.URL, err)
			time.Sleep(delay)
			if err = s.Check(client); err != nil {
				failed++
			}
			answered = answered || !unanswered(err)
		}
		if answered {
			silent = 0
		} else {
			silent++
		}
		s.CORS = s.Status == model.GOOD && s.CheckCORS(client)
		log.Debugf("%s => %s @ %v, cors=%v", s.URL, s.Status.String(), s.Latency, s.CORS)
	}
}
