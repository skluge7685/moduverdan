import hashlib
import json
from pathlib import Path

from jsonschema import Draft202012Validator

root = Path(__file__).resolve().parents[1]
schema = json.loads((root / "docs/module-contract/manifest.schema.json").read_text())
manifest = json.loads((root / "modules/reference/manifest.json").read_text())

Draft202012Validator.check_schema(schema)
Draft202012Validator(schema).validate(manifest)

for migration in manifest["migrations"]:
    path = (root / "modules/reference" / migration["path"]).resolve()
    if not path.is_relative_to(root / "modules/reference"):
        raise ValueError(f"migration path escapes the module bundle: {migration['path']}")
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    if migration["checksum"] != f"sha256:{digest}":
        raise ValueError(f"migration checksum does not match: {migration['path']}")

declared = {(root / "modules/reference" / m["path"]).resolve() for m in manifest["migrations"]}
shipped = set((root / "modules/reference/backend/migrations").resolve().glob("*.sql"))
if declared != shipped:
    raise ValueError(f"manifest migrations do not match shipped files: {sorted(p.name for p in declared ^ shipped)}")
versions = [m["version"] for m in manifest["migrations"]]
if versions != list(range(1, len(versions) + 1)):
    raise ValueError(f"migration versions must be consecutive starting at 1: {versions}")

print("Reference manifest, schema, and migration checksums are valid.")
