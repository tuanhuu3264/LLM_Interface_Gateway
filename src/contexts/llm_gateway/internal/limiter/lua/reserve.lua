-- reserve.lua: hold tokens against the tenant's monthly quota (decision D19)
-- and charge the tokens-per-minute bucket (D18).
-- KEYS[1] = {t:<tenant>}:q:<YYYY-MM>    HASH with fields used, reserved
-- KEYS[2] = {t:<tenant>}:qr:<YYYY-MM>   ZSET, member "<request_id>:<tokens>", score = expiry ms
-- KEYS[3] = {t:<tenant>}:tpm            HASH with fields tpm_u, tpm_ts (1 token = 60000 units)
-- ARGV[1] = now_ms
-- ARGV[2] = tokens         tokens to hold (integer > 0, chosen by Go)
-- ARGV[3] = hard_cap       hard cap in tokens (quota * permille / 1000)
-- ARGV[4] = member         "<request_id>:<tokens>"
-- ARGV[5] = expires_ms     when this hold expires if it is never settled
-- ARGV[6] = keep_until_ms  PEXPIREAT for the period keys (end of period + 35 days)
-- ARGV[7] = tpm            tokens per minute, 0 = no limit
-- Returns one of:
--   { 1, used, reserved }   held; used is the value before this request
--   { 0, used }             hard cap reached
--   {-1, remaining }        the hold does not fit below the hard cap
--   {-2, retry_after_ms }   the tokens-per-minute bucket is empty


local qKey, rKey, tKey = KEYS[1], KEYS[2], KEYS[3]
local now = tonumber(ARGV[1])
local tokens = tonumber(ARGV[2])
local hard_cap = tonumber(ARGV[3])
local member = ARGV[4]
local expires = tonumber(ARGV[5])
local keep = tonumber(ARGV[6])
local tpm = tonumber(ARGV[7])

-- 1. Drop holds of requests that died without settling (at most 64 per call)
local stale = redis.call("ZRANGEBYSCORE",    rKey, "-inf", now, "LIMIT", 0, 64)  -- đúng

for _, m in ipairs(stale) do 
    local t = tonumber(m:match(":(%d+)$"))
    if t then 
        redis.call("HINCRBY", qKey, "reserved", -t)
    end
    redis.call("ZREM", rKey, m)
end

-- 2. Quota position for this period
local q = redis.call("HMGET", qKey, "used", "reserved")
local used = tonumber(q[1]) or 0
local reserved = tonumber(q[2]) or 0
if reserved < 0 then reserved = 0 end 

if used >= hard_cap then 
    return {0, used} 
end

if used + reserved + tokens > hard_cap then 
    return {-1, math.max(0, hard_cap - used - reserved)}
end


-- 3. Tokens per minute bucket. Unit 1/60000 token, so the refill per ms is tpm 

if tpm > 0 then
  local cap  = tpm * 60000
  local cost = tokens * 60000
  local b = redis.call("HMGET", tkey, "tpm_u", "tpm_ts")
  local level = tonumber(b[1])
  local ts    = tonumber(b[2])
  if level == nil then
    level, ts = cap, now
  end
  if now < ts then now = ts end
  level = math.min(cap, level + (now - ts) * tpm)

  local need = math.min(cost, cap)   -- a hold bigger than the bucket waits for a full one
  if level < need then
    return {-2, math.floor((need - level + tpm - 1) / tpm)}
  end
  level = level - cost               -- may go below zero: refill pays the debt back
  redis.call("HSET", tkey, "tpm_u", level, "tpm_ts", now)
  local full_ms = math.floor((cap - level + tpm - 1) / tpm)
  redis.call("PEXPIRE", tkey, full_ms + 1000)
end

-- 4. Commit the hold.
redis.call("HINCRBY", qkey, "reserved", tokens)
redis.call("ZADD", rkey, expires, member)
redis.call("PEXPIREAT", qkey, keep)
redis.call("PEXPIREAT", rkey, keep)

return {1, used, reserved + tokens}
