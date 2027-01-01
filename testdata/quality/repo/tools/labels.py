"""Print shelf labels for seed packets."""
import csv

LABEL_WIDTH = 32


def format_label(number, species, variety, year):
    """One label: number on top, then what is inside and when it was harvested."""
    name = f"{species} '{variety}'"
    if len(name) > LABEL_WIDTH:
        name = name[: LABEL_WIDTH - 1] + "…"
    return f"{number}\n{name}\nharvest {year}"


def read_packets(path):
    """Read the packet export; rows without a number are skipped."""
    with open(path, newline="", encoding="utf-8") as handle:
        return [row for row in csv.DictReader(handle) if row.get("number")]
