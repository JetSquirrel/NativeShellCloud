# Watch, from Native Shell Cloud: is the app up, and what does its backend answer?
# The first row reads what `nshc watch` and `nshc dev --watch` check. The others read the requests
# that `nshc dev --watch` records, and say that a table is missing until it has recorded one.
dashboard "nshc-watch" {
  title       = "Watch"
  description = "Checks and requests of Native Shell apps on this machine"
  time_range  = "1h"
  refresh     = "10s"
  tags        = ["nshc"]

  variable "app" {
    multi = true
    all   = true
    query = "SELECT DISTINCT app FROM nshc_watch ORDER BY app"
  }

  row "Is it up" {
    panel "failing" {
      title       = "Checks failing now"
      description = "By the last run of each check in the time range"
      type        = "stat"
      width       = 6
      height      = 4
      thresholds  = [{ value = 1, color = "#e34948" }]
      sql         = <<-SQL
        SELECT count(*) FROM (
          SELECT app, origin, check_name, last_value(ok ORDER BY greptime_timestamp) AS ok
          FROM nshc_watch
          WHERE app IN ($app) AND $__timeFilter(greptime_timestamp)
          GROUP BY 1, 2, 3
        ) AS latest WHERE ok = 0
      SQL
    }

    panel "passed" {
      title    = "Checks passed"
      type     = "stat"
      width    = 6
      height   = 4
      unit     = "percent"
      decimals = 2
      sql      = <<-SQL
        SELECT 100.0 * sum(ok) / count(*) FROM nshc_watch
        WHERE app IN ($app) AND $__timeFilter(greptime_timestamp)
      SQL
    }

    panel "check_p95" {
      title  = "p95 time of a check"
      type   = "stat"
      width  = 6
      height = 4
      unit   = "ms"
      sql    = <<-SQL
        SELECT approx_percentile_cont(ms, 0.95) FROM nshc_watch
        WHERE app IN ($app) AND $__timeFilter(greptime_timestamp)
      SQL
    }

    panel "last_check" {
      title       = "Seconds since the last check"
      description = "Nothing is checked while this machine sleeps or nshc is not running"
      type        = "stat"
      width       = 6
      height      = 4
      decimals    = 0
      thresholds  = [{ value = 120, color = "#e08a1e" }]
      sql         = <<-SQL
        SELECT date_part('epoch', now()) - date_part('epoch', max(greptime_timestamp)) FROM nshc_watch
        WHERE app IN ($app)
      SQL
    }

    panel "check_time" {
      title  = "Time of each check"
      type   = "timeseries"
      width  = 12
      height = 8
      unit   = "ms"
      legend = "{{app}} {{check_name}}"
      sql    = <<-SQL
        SELECT date_bin('$__interval'::INTERVAL, greptime_timestamp) AS t, app, check_name, avg(ms) AS ms
        FROM nshc_watch
        WHERE app IN ($app) AND $__timeFilter(greptime_timestamp)
        GROUP BY 1, 2, 3
        ORDER BY 1
      SQL
    }

    panel "failures" {
      title  = "What failed: the latest first"
      type   = "table"
      width  = 12
      height = 8
      sql    = <<-SQL
        SELECT greptime_timestamp AS at, got AS problem, check_name AS failed, app, origin
        FROM nshc_watch
        WHERE ok = 0 AND app IN ($app) AND $__timeFilter(greptime_timestamp)
        ORDER BY greptime_timestamp DESC
        LIMIT 50
      SQL
    }
  }

  row "Requests, from nshc dev --watch" {
    panel "requests" {
      title  = "Requests"
      type   = "stat"
      width  = 6
      height = 4
      sql    = <<-SQL
        SELECT count(*) FROM opentelemetry_traces
        WHERE scope_name = 'nshc' AND service_name IN ($app) AND $__timeFilter("timestamp")
      SQL
    }

    panel "errors" {
      title       = "Errors"
      description = "Answered with HTTP 5xx"
      type        = "stat"
      width       = 6
      height      = 4
      thresholds  = [{ value = 1, color = "#e34948" }]
      sql         = <<-SQL
        SELECT count(*) FROM opentelemetry_traces
        WHERE scope_name = 'nshc' AND "span_attributes.http.response.status_code" >= 500
          AND service_name IN ($app) AND $__timeFilter("timestamp")
      SQL
    }

    panel "refused" {
      title       = "Sign-ins refused"
      description = "A wrong or expired code"
      type        = "stat"
      width       = 6
      height      = 4
      sql         = <<-SQL
        SELECT count(*) FROM opentelemetry_traces
        WHERE scope_name = 'nshc' AND "span_attributes.http.route" = '/api/auth/verify'
          AND "span_attributes.http.response.status_code" = 401
          AND service_name IN ($app) AND $__timeFilter("timestamp")
      SQL
    }

    panel "request_p95" {
      title  = "p95 duration"
      type   = "stat"
      width  = 6
      height = 4
      unit   = "ms"
      sql    = <<-SQL
        SELECT approx_percentile_cont(duration_nano, 0.95) / 1000000.0 FROM opentelemetry_traces
        WHERE scope_name = 'nshc' AND service_name IN ($app) AND $__timeFilter("timestamp")
      SQL
    }

    panel "by_status" {
      title  = "Answers by status"
      type   = "timeseries"
      width  = 12
      height = 8
      legend = "{{status}}"
      sql    = <<-SQL
        SELECT date_bin('$__interval'::INTERVAL, "timestamp") AS t,
          CAST("span_attributes.http.response.status_code" AS STRING) AS status, count(*) AS answers
        FROM opentelemetry_traces
        WHERE scope_name = 'nshc' AND service_name IN ($app) AND $__timeFilter("timestamp")
        GROUP BY 1, 2
        ORDER BY 1
      SQL
    }

    panel "routes" {
      title  = "Routes: the slowest first"
      type   = "table"
      width  = 12
      height = 8
      sql    = <<-SQL
        SELECT service_name AS app, span_name AS request, count(*) AS requests,
          sum(CASE WHEN "span_attributes.http.response.status_code" >= 500 THEN 1 ELSE 0 END) AS errors,
          round(approx_percentile_cont(duration_nano, 0.95) / 1000000.0, 2) AS p95_ms
        FROM opentelemetry_traces
        WHERE scope_name = 'nshc' AND service_name IN ($app) AND $__timeFilter("timestamp")
        GROUP BY 1, 2
        ORDER BY p95_ms DESC
        LIMIT 30
      SQL
    }
  }
}
