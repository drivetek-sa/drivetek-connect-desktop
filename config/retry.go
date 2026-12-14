package config

import "time"

// setAsideRetryDelays are the pauses between tries to move an untrusted
// entry aside on Windows, about 5 s in all. A process that has just exited
// (an old UI holding its log, an MSI upgrade closing files) can keep a
// handle open for a moment, and a refusal then would stop the service and
// roll back the upgrade that started it.
var setAsideRetryDelays = []time.Duration{
	250 * time.Millisecond,
	500 * time.Millisecond,
	time.Second,
	1250 * time.Millisecond,
	2 * time.Second,
}

// retryWithBackoff runs op until it succeeds, sleeping each of delays in turn
// between tries, and returns op's last error once delays run out.
func retryWithBackoff(delays []time.Duration, sleep func(time.Duration), op func() error) error {
	err := op()
	for _, d := range delays {
		if err == nil {
			return nil
		}
		sleep(d)
		err = op()
	}
	return err
}
