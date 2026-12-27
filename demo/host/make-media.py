# Build step only, not in the image: 40 media files and the partner's
# catalogue of checksums, which is out of date for 16 of them.
import hashlib, json, os

catalog = {}
os.makedirs("outbox")
for i in range(1, 41):
    name, body = f"img-{i:03}.jpg", os.urandom(4096)
    with open(os.path.join("outbox", name), "wb") as f:
        f.write(body)
    old = os.urandom(8) if i % 5 in (2, 4) else body
    catalog[name] = hashlib.sha256(old).hexdigest()
with open("catalog.json", "w") as f:
    json.dump(catalog, f, indent=1)
