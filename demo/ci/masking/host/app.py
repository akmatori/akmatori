import time
import psycopg2

env = dict(line.rstrip("\n").split("=", 1) for line in open("/srv/orders/orders.env") if "=" in line)


def log(msg):
    print(time.strftime("%FT%TZ", time.gmtime()), msg)


log("orders 2.3.0 started")
while True:
    try:
        psycopg2.connect(env["DATABASE_URL"]).close()
        log("GET /orders 200")
    except psycopg2.OperationalError as e:
        log(f"ERROR GET /orders 500 {str(e).strip()}")
        log(f"DEBUG request headers: host=orders authorization: Bearer {env['SERVICE_JWT']}")
    time.sleep(2)
