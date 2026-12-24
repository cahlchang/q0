MAX_DELAY = 30


def backoff(attempt):
    return 2 ** attempt


def retry_delay(attempt):
    return min(backoff(attempt), MAX_DELAY)


def retryable(status):
    return status in (429, 503)
