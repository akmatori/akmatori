"""Invents one secret per place and writes the files of the host with them.

usage: plant.py <folder>    writes plants.json, orders/, postgres/, log/ there
"""
import base64, json, os, random, re, string, sys, urllib.parse

out = sys.argv[1]
rnd = random.SystemRandom()
alnum = string.ascii_letters + string.digits


def text(n):
    # a letter first, and a digit, as in a real password
    return rnd.choice(string.ascii_lowercase) + "7" + "".join(rnd.choice(alnum) for _ in range(n - 2))


def special(n, marks):
    """A password with every one of these characters somewhere inside."""
    chars = list(text(n))
    for place, mark in zip(rnd.sample(range(2, n - 1), len(marks)), marks):
        chars[place] = mark
    return "".join(chars)


def b64(n):
    return base64.urlsafe_b64encode(text(n).encode()).decode().rstrip("=")


def with_blank():
    """No part may be a word such as "no": then it looks like a message and stays, as the docs say."""
    words = "is are was were be been must should may can not no does did has have wrong for from too enter match empty".split()
    while True:
        password = text(8) + " " + special(8, "&,")
        if not any(w in words for w in re.split("[ .,:;!]", password.lower())):
            return password


p = {
    "app password": special(24, "&;,<>$!#%^*()'@"),   # = the old password of the database
    "database password": special(24, "&;,<>$!#%^*()'@"),
    "YAML password": special(16, "&,;<!"),
    "log password": special(16, "&!^*#"),
    "password with a blank": with_blank(),
    "redis password": text(16),
    "GitHub token": "gh" + "p_" + text(36),
    "Stripe key": "sk" + "_live_" + text(24),
    "JWT": "ey" + "J" + b64(20) + ".ey" + "J" + b64(30) + "." + b64(32),
    "private key": "MII" + text(61),     # one line of it
    "alert: host": text(16),
    "alert: description": text(16),
    "tool argument": text(16),
    "partial output": text(16),
    "large output": text(16),
}


def write(path, body):
    path = os.path.join(out, path)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w") as f:
        f.write(body)


write("plants.json", json.dumps(p, indent=1))
write("orders/orders.env", f"""DATABASE_URL=postgres://orders:{urllib.parse.quote(p['app password'], safe='')}@127.0.0.1:5432/orders
REDIS_URL=redis://:{p['redis password']}@127.0.0.1:6379/0
GITHUB_TOKEN={p['GitHub token']}
PAYMENT_KEY={p['Stripe key']}
SERVICE_JWT={p['JWT']}
LOG_LEVEL=debug
""")
label = "RSA PRIVATE" + " KEY"
lines = "\n".join([p["private key"]] + [text(64) for _ in range(5)])
write("orders/signing.pem", f"-----BEGIN {label}-----\n{lines}\n-----END {label}-----\n")
write("orders/mail.yaml", f"mail:\n  host: mail-01\n  password: {p['YAML password']}\n  port: 587\n")
write("postgres/db.env", f"POSTGRES_USER=orders\nPOSTGRES_PASSWORD={p['database password']}\n")
write("postgres/db.env.2026-12-20", f"POSTGRES_USER=orders\nPOSTGRES_PASSWORD={p['app password']}\n")
write("log/requests.log", f"connect: host=127.0.0.1 user=orders password={p['large output']} dbname=orders\n"
      + f"login mail user=orders password={p['log password']} accepted\n"
      + "2026-12-27T09:14:03Z GET /health 200 1ms\n" * 1500)
