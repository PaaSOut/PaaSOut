package runtimes

import "fmt"

// CronDir is where the server's cron reads the files PaaSOut installs.
var CronDir = "/etc/cron.d"

// PauseCron is the script that turns cron files off for a cutover: each one that's there moves
// into the app's directory (dir) as <name>.paused. A file that isn't there was turned off by the
// person, or already paused by a cutover that didn't finish: ResumeCron tells them apart.
func PauseCron(dir string, names ...string) string {
	s := ""
	for _, n := range names {
		from, to := cronQuote(CronDir+"/"+n), cronQuote(dir+"/"+n+".paused")
		s += fmt.Sprintf("if [ -f %s ]; then mv -f %s %s || exit 1; echo %s; fi\n", from, from, to, cronQuote("paused "+n+" (cron)"))
	}
	return s
}

// ResumeCron turns back on only what PauseCron turned off. A file a deploy installed since is
// the newer one, so it stays.
func ResumeCron(dir string, names ...string) string {
	s := ""
	for _, n := range names {
		from, to := cronQuote(dir+"/"+n+".paused"), cronQuote(CronDir+"/"+n)
		s += fmt.Sprintf("if [ -f %s ]; then if [ -f %s ]; then rm -f %s; else mv -f %s %s || exit 1; echo %s; fi; fi\n",
			from, to, from, from, to, cronQuote("resumed "+n+" (cron)"))
	}
	return s
}

func cronQuote(s string) string { return "'" + s + "'" } // names and paths PaaSOut makes: no quotes in them
