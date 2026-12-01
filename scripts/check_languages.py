#!/usr/bin/env python3
"""Every language must have every text of English, with the same placeholders, tags and the plural forms of the language."""
import json
import os
import re
import sys
import xml.etree.ElementTree as ET

ROOT = sys.argv[1] if len(sys.argv) > 1 else os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")
PLURALS = {lang: ["one", "other"] for lang in ("en", "de")}
PLURALS.update({lang: ["one", "many", "other"] for lang in ("fr", "es", "it", "pt-BR")})
PLURALS["pl"] = ["one", "few", "many", "other"]
WEB = {"de": "de-DE", "fr": "fr-FR", "es": "es-ES", "it": "it-IT", "pt-BR": "pt-BR", "pl": "pl-PL"}
NAMESPACES = ["common", "application", "dashboard", "image_editor", "markdown_editor"]
PLACEHOLDER = re.compile(r"\{\{.*?\}\}|%\{\w+\}|%%|%(?:\d+\$)?[sd]|</?[a-zA-Z0-9]+[^<>]*>")
FORMS = ["zero", "one", "two", "few", "many", "other"]

errors = []


def fail(*parts):
    errors.append(" ".join(parts))


def unique(pairs):
    found = dict(pairs)
    if len(found) != len(pairs):
        raise ValueError("a key is there twice: %s" % [k for k, _ in pairs if sum(k == p for p, _ in pairs) > 1][0])
    return found


def flat(value, path=""):
    if isinstance(value, (dict, list)):
        items = value.items() if isinstance(value, dict) else enumerate(value)
        return {k: v for name, child in items for k, v in flat(child, f"{path}.{name}" if path else str(name)).items()}
    return {path: value}


def read(path, parse):
    try:
        with open(os.path.join(ROOT, path), encoding="utf-8") as file:
            return parse(file.read())
    except (OSError, ValueError, ET.ParseError) as error:
        fail(path, "cannot be read:", str(error))
        return {}


def parse_json(text):
    return flat(json.loads(text, object_pairs_hook=unique))


# The plain form of app.yaml: a key, and below it one quoted text for each language.
def parse_yaml(text):
    texts, key = {}, None
    for number, line in enumerate(text.splitlines(), 1):
        top, entry = re.fullmatch(r"(\w+):", line), re.fullmatch(r'  ([\w-]+): (".*")', line)
        if top and top[1] not in texts:
            key, texts[top[1]] = top[1], {}
        elif entry and key and entry[1] not in texts[key]:
            texts[key][entry[1]] = json.loads(entry[2])
        elif line and not line.startswith("#") and line != "_version: 2":
            raise ValueError(f"line {number}")
    return texts


# A plural text becomes one key for each form, as in the web app but with "#": a name may end in "_other".
def parse_xml(text):
    pairs = []
    for node in ET.fromstring(text):
        if node.get("translatable") == "false":
            continue
        for part in [node] if node.tag == "string" else node:
            form = part.get("quantity")
            value = "".join(part.itertext()) + "".join(f"<{child.tag}></{child.tag}>" for child in part)
            if re.search(r"(?<!\\)'", value) and not re.fullmatch(r'".*"', value, re.S):
                raise ValueError(f"apostrophe without a backslash in {node.get('name')}")
            pairs.append((node.get("name") + (f"#{form}" if form else ""), value))
    return unique(pairs)


def placeholders(text):
    return sorted(PLACEHOLDER.findall(str(text)))


def compare(where, lang, english, texts, mark="_"):
    form_end = re.compile(f"{mark}({'|'.join(FORMS)})$")

    def same(key, source):
        wanted, found = placeholders(english[source]), placeholders(texts[key])
        one = key == source or key.endswith(mark + "one")
        # A text for one may or may not name the number.
        if plural and one:
            wanted, found = [[p for p in ps if p not in ("{{count}}", "%d")] for ps in (wanted, found)]
        if wanted != found:
            fail(where, key, "has", str(found), "instead of", str(wanted))

    bases = [form_end.sub("", key) for key in english]
    for base in dict.fromkeys(b if b + mark + "other" in english else k for k, b in zip(english, bases)):
        other = base + mark + "other"
        plural = other in english
        forms = [form for form in FORMS if base + mark + form in texts]
        # Without plural forms in English the language may still have them.
        if base in texts:
            source = base if base in english else base + mark + "one"
            if source in english:
                same(base, source)
        elif not plural and not forms:
            fail(where, "lacks", base)
            continue
        if plural or forms:
            for form in forms:
                same(base + mark + form, other if plural else base)
                if form not in PLURALS[lang]:
                    fail(where, base, "has the plural form", form)
            for form in PLURALS[lang]:
                if form not in forms and not (form == "one" and base in texts):
                    fail(where, base, "lacks the plural form", form)


folders = [
    ("frontend/public/locales", {"en-US", *WEB.values()}),
    ("desktop/ui/public/locales", {"en-US", *WEB}),
]
for folder, wanted in folders:
    if set(os.listdir(os.path.join(ROOT, folder))) != wanted:
        fail(folder, "must have the languages", str(sorted(wanted)))

tray = read("desktop/locales/app.yaml", parse_yaml)
resources = "android/app/src/main/res"
android = sorted(f for f in os.listdir(os.path.join(ROOT, resources, "values")) if f.startswith("strings"))
for lang, code in WEB.items():
    for name in NAMESPACES:
        path = f"frontend/public/locales/{code}/{name}.json"
        compare(path, lang, read(path.replace(code, "en-US"), parse_json), read(path, parse_json))
    path = f"desktop/ui/public/locales/{lang}/common.json"
    compare(path, lang, read("desktop/ui/public/locales/en-US/common.json", parse_json), read(path, parse_json))
    compare(f"app.yaml {lang}", lang, *({k: v[code] for k, v in tray.items() if code in v} for code in ("en-US", lang)))
    for name in android:
        path = f"{resources}/values-{lang.replace('-', '-r')}/{name}"
        compare(path, lang, read(f"{resources}/values/{name}", parse_xml), read(path, parse_xml), "#")
for line in errors:
    print(line)
print(f"Languages: {len(errors)} problems")
sys.exit(1 if errors else 0)
