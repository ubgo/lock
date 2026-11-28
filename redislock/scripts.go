package redislock

import "github.com/redis/go-redis/v9"

// releaseScript deletes the lock key only if the value still matches
// our holder's unique value. Without this guard, a Release from a
// holder whose TTL already expired could blow away a SUCCESSOR's
// lock — silently breaking the mutex.
//
// KEYS[1] = lock key
// ARGV[1] = expected holder value
//
// Returns 1 if the key was deleted (we held it), 0 if not (lock lost).
var releaseScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("DEL", KEYS[1])
else
    return 0
end
`)

// extendScript extends the TTL on the lock key only if the value
// still matches our holder. Used for periodic auto-renewal so a
// long-running healthy job doesn't lose its lock to TTL expiry.
//
// KEYS[1] = lock key
// ARGV[1] = expected holder value
// ARGV[2] = new TTL in milliseconds
//
// Returns 1 if extended, 0 if the lock is no longer ours.
var extendScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
    return redis.call("PEXPIRE", KEYS[1], ARGV[2])
else
    return 0
end
`)

// fenceScript returns the next fencing token for a name: one more than
// the counter, or the server's clock in microseconds if that is
// larger, and stores it. It touches one key, so it works on Redis
// Cluster.
//
// The clock floor keeps tokens rising when the counter key is lost.
// The key has no TTL, but eviction under maxmemory, a FLUSHDB or a
// failover before the last INCR was replicated can still drop it or
// set it back; a plain INCR then restarted at 1 and handed out tokens
// a downstream fence had already seen. Every token is at most its
// issue time in microseconds (unless more than a million locks of one
// name are taken per second for long enough to push the counter past
// the clock), so a counter rebuilt from the clock starts above every
// earlier token, as long as the server clock (the new primary's, after
// a failover) has not gone back.
//
// The value is built and stored as a decimal string and compared as a
// Lua number (exact below 2^53, which microsecond time stays under
// until the 2250s). The counter itself is only ever changed by INCR
// and SET of that string, never through a Lua float.
//
// KEYS[1] = fence key
//
// Returns the new token: the clock string, or INCR's integer (returned
// as a number, which Redis turns back into an exact integer reply;
// tostring would format it as a float). A counter that is not an integer
// fails the script (no Holder without a token).
var fenceScript = redis.NewScript(`
if redis.replicate_commands then redis.replicate_commands() end
local t = redis.call("TIME")
local nowstr = t[1] .. string.rep("0", 6 - string.len(t[2])) .. t[2]
local nxt = redis.call("INCR", KEYS[1])
if nxt < tonumber(nowstr) then
    redis.call("SET", KEYS[1], nowstr)
    return nowstr
end
return nxt
`)
