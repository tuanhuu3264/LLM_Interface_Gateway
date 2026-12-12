-- settle.lua: turn a hold into real usage (decision D19).
-- The hold lives in the period the request started in; the real tokens are
-- charged to the period it ended in.
-- KEYS[1] = {t:<tenant>}:q:<start YYYY-MM>    HASH with fields used, reserved
-- KEYS[2] = {t:<tenant>}:qr:<start YYYY-MM>   ZSET of holds
-- KEYS[3] = {t:<tenant>}:q:<end YYYY-MM>      HASH with fields used, reserved
-- KEYS[4] = {t:<tenant>}:tpm                  HASH with fields tpm_u, tpm_ts
-- ARGV[1] = member         "<request_id>:<held tokens>", as given to reserve.lua
-- ARGV[2] = actual         tokens really used (integer >= 0; 0 = failed before any token)
-- ARGV[3] = quota          plan quota T in tokens (not the hard cap)
-- ARGV[4] = keep_until_ms  PEXPIREAT for the end-period key
-- ARGV[5] = tpm            tokens per minute, 0 = no limit
-- Returns {within, overage, used_after}


local start_q, start_r, end_q, tkey = KEYS[1], KEYS[2], KEYS[3], KEYS[4]
local member = ARGV[1]
local actual = tonumber(ARGV[2])
local quota  = tonumber(ARGV[3])
local keep   = tonumber(ARGV[4])
local tpm    = tonumber(ARGV[5])

local held = tonumber(string.match(member, ":(%d+)$")) or 0

-- 1. Release the hold, unless reserve.lua's sweep already did.
if redis.call("ZREM", start_r, member) == 1 then
  redis.call("HINCRBY", start_q, "reserved", -held)
end

-- 2. Charge the real tokens to the period the request ended in.
local before = tonumber(redis.call("HGET", end_q, "used")) or 0
local after  = redis.call("HINCRBY", end_q, "used", actual)
redis.call("PEXPIREAT", end_q, keep)

-- 3. Split into the part inside the quota and the part above it (PC-6).
local within  = math.max(0, math.min(actual, quota - before))
local overage = actual - within

-- 4. Give the unused part of the hold back to the tokens-per-minute bucket.
if tpm > 0 and held ~= actual then
  local level = tonumber(redis.call("HGET", tkey, "tpm_u"))
  if level then                      -- no key: the bucket is already full
    local cap = tpm * 60000
    level = math.min(cap, level + (held - actual) * 60000)
    redis.call("HSET", tkey, "tpm_u", level)
  end
end

return {within, overage, after}
