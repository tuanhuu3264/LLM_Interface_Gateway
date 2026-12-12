-- rate.lua: token bucket for requests per second (decision D18).
-- KEYS[1] = {t:<tenant>}:rl      HASH with fields rps_milli, rps_ts
-- ARGV[1] = now_ms               caller's clock in ms (integer)
-- ARGV[2] = rate                 requests per second (integer > 0)
-- ARGV[3] = burst                bucket size in requests (integer > 0)
-- Returns {allowed (1 or 0), retry_after_ms, remaining_milli}



local key = KEYS[1] 
local now = tonumber(ARGV[1])
local rate = tonumber(ARGV[2])
local burst = tonumber(ARGV[3])

local cap = burst * 1000    
local cost = 1000


local state = redis.call("HMGET", key, "rps_milli", "rps_ts")
local level = tonumber(state[1]) 
local ts = tonumber(state[2])

if level == nil then 
    level = cap 
    ts = now 
end 

if now < ts then 
    now = ts 
end 

level = math.min(cap, level + (now - ts)*rate)

local allowed, retry = 0, 0 
if level >= cost then 
    level = level - cost 
    allowed = 1 
else 
    retry = math.floor((cost - level + rate - 1) / rate)
end

redis.call("HSET", key, "rps_milli", level, "rps_ts", now)

redis.call("PEXPIRE", key, 2 * math.floor((cap + rate - 1) / rate))

return {allowed, retry, level}