#!/usr/bin/env python3
"""Generate a deterministic ~100 MiB messy company document corpus.

The corpus is entirely fictional and combines realistic documents with parser
traps (OCR-only scans, encrypted/corrupted files, weird encodings, duplicate
content, misnamed containers, nested archives, email attachments, etc.).

Dependencies (install in a temporary environment):
  uv venv /tmp/corpus_venv
  uv pip install --python /tmp/corpus_venv/bin/python \
      reportlab python-docx openpyxl xlsxwriter python-pptx pypdf pillow

Usage:
  /tmp/corpus_venv/bin/python scripts/gen_messy_corpus_100mb.py \
      --out testdata/messy_company_data_100MB
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import io
import json
import os
import random
import shutil
import textwrap
import zipfile
from datetime import date, datetime, timedelta
from email.message import EmailMessage
from pathlib import Path

from docx import Document
from openpyxl import Workbook
from openpyxl.styles import Font
from PIL import Image, ImageDraw, ImageFilter, ImageFont
from pptx import Presentation
from pptx.util import Inches, Pt
from pypdf import PdfReader, PdfWriter
from reportlab.lib import colors
from reportlab.lib.pagesizes import A4
from reportlab.lib.styles import ParagraphStyle, getSampleStyleSheet
from reportlab.lib.units import cm
from reportlab.pdfgen import canvas
from reportlab.platypus import (
    PageBreak,
    Paragraph,
    SimpleDocTemplate,
    Spacer,
    Table,
    TableStyle,
)
import xlsxwriter

SEED = 20261215
rng = random.Random(SEED)
FONT_REGULAR = "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf"
FONT_BOLD = "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf"

CLIENTS = [
    "Abyssinia Coffee Export",
    "Rift Valley Flowers",
    "Blue Nile Textiles",
    "Entoto Pharma",
    "Sheba Cement",
    "Awash Agro",
]
ROUTES = [
    "Addis-Djibouti",
    "Addis-Hawassa",
    "Addis-Adama",
    "Adama-Mekelle",
    "Addis-Bahir Dar",
    "Addis-Dire Dawa",
]
TRUCKS = ["3-AA-77241", "3-AA-56210", "3-AA-88432", "3-AA-64017", "3-AA-39126", "3-AA-91873"]
DRIVERS = ["Jemal Nuri", "Almaz Desta", "Tariku Lemma", "Genet Alemayehu", "Fikadu Assefa", "Mulu Tsegaye"]
REMARKS = ["late", "ok", "POD missing", "??", "gearbox failure", "customs hold", "flat tyre"]


def font(size: int, bold: bool = False):
    return ImageFont.truetype(FONT_BOLD if bold else FONT_REGULAR, size)


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def write_text(path: Path, text: str, encoding: str = "utf-8") -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(text.encode(encoding))


def build_docx(path: Path, title: str, version_line: str, leave_days: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    doc = Document()
    doc.add_heading(title, level=1)
    doc.add_paragraph(version_line)
    doc.add_heading("1. Annual leave", level=1)
    doc.add_paragraph(f"Drivers receive {leave_days} working days of annual leave.")
    doc.add_heading("2. Per diem", level=1)
    table = doc.add_table(rows=1, cols=3)
    table.style = "Table Grid"
    hdr = table.rows[0].cells
    hdr[0].text = "Route"
    hdr[1].text = "Per diem (ETB)"
    hdr[2].text = "Notes"
    for route, amount, note in [
        ("Addis-Djibouti", "2,600", "Includes border overnight"),
        ("Addis-Hawassa", "1,200", "Same-day return"),
        ("Addis-Adama", "650", ""),
    ]:
        row = table.add_row().cells
        row[0].text = route
        row[1].text = amount
        row[2].text = note
    for para in [
        "Claims need receipts",
        "Submit within 7 days",
        "Approval: Fleet Manager",
        "Zagwe Freight - HR",
    ]:
        doc.add_paragraph(para)
    doc.save(path)


def build_casebook(path: Path, sections: int = 90) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    doc = Document()
    doc.add_heading("Operations Manual and Case Book (2026 edition)", level=1)
    for s in range(1, sections + 1):
        route = ROUTES[s % len(ROUTES)]
        doc.add_heading(f"{s}. Case file: {route}", level=1)
        for c in range(1, 6):
            ref = 90000 + s * 10 + c
            doc.add_heading(f"{s}.{c} Case", level=2)
            client = CLIENTS[(s + c) % len(CLIENTS)]
            truck = TRUCKS[(s + c) % len(TRUCKS)]
            driver = DRIVERS[(s + c) % len(DRIVERS)]
            if (s + c) % 7 == 0:
                doc.add_paragraph(
                    f"Reference SH-{ref}: {client} booked a {route} movement. Truck {truck} was assigned to {driver}. "
                    f"The run finished {10 + (s * c) % 50} hours behind plan because of missing paperwork. "
                    f"Dire Dawa Diesel Works sent a mechanic. The load weighed {(s * 137 + c * 53) % 24000 + 3000} kg and reference SH-{ref} was opened."
                )
            else:
                doc.add_paragraph(
                    f"Reference SH-{ref}: {client} booked a {route} movement. Truck {truck} was assigned to {driver}. "
                    f"The run finished {3 + (s + c) % 55} hours behind plan because of a flat tyre. "
                    f"Dispatch informed the client by phone. The load weighed {(s * 211 + c * 71) % 24000 + 3000} kg and reference SH-{ref} was opened."
                )
    doc.save(path)


def build_pptx(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    prs = Presentation()
    slide = prs.slides.add_slide(prs.slide_layouts[0])
    slide.shapes.title.text = "2027 Strategy"
    slide.placeholders[1].text = "Board meeting, 20 November 2026 - Yonas Girma"

    slide = prs.slides.add_slide(prs.slide_layouts[1])
    slide.shapes.title.text = "Priorities"
    tf = slide.placeholders[1].text_frame
    tf.text = "Open Dire Dawa depot in Q2 2027"
    for line in [
        "Add 6 Volvo FH trucks",
        "Launch client tracking portal (Project Bale)",
        "Reduce fuel spend by 8%",
    ]:
        p = tf.add_paragraph()
        p.text = line
        p.level = 0
    slide.notes_slide.notes_text_frame.text = (
        "Not for distribution: Project Bale is led by Meron Haile. Budget ETB 4.2M."
    )

    slide = prs.slides.add_slide(prs.slide_layouts[5])
    slide.shapes.title.text = "Revenue plan (ETB M)"
    rows, cols = 2, 5
    table = slide.shapes.add_table(rows, cols, Inches(1), Inches(2), Inches(8), Inches(1.5)).table
    for i, h in enumerate(["Q1", "Q2", "Q3", "Q4 target"]):
        table.cell(0, i + 1).text = h
    table.cell(1, 0).text = "2027 plan"
    for i, v in enumerate(["42.1", "46.3", "50.8", "55.0"]):
        table.cell(1, i + 1).text = v

    slide = prs.slides.add_slide(prs.slide_layouts[6])
    box = slide.shapes.add_textbox(Inches(1), Inches(1.5), Inches(8), Inches(2))
    box.text_frame.text = "Q4 2026 revenue: ETB 52.7 million"
    prs.save(path)


def build_fleet_register(path: Path) -> None:
    wb = Workbook()
    ws = wb.active
    ws.title = "Fleet"
    ws.merge_cells("A1:F1")
    ws["A1"] = "ZAGWE FLEET REGISTER (do not edit!!)"
    ws["A1"].font = Font(bold=True)
    # Blank row 2 intentionally separates the title from the header.
    headers = ["Plate", "Model", "Year", "Driver", "Odometer km", "Status"]
    for i, h in enumerate(headers, 1):
        ws.cell(row=3, column=i, value=h)
    fleet_rows = [
        ["3-AA-77241", "Sinotruk Howo", "2020", "Jemal Nuri", "388400", "In repair"],
        ["3-AA-56210", "Volvo FH", "2022", "Almaz Desta", "210300", "Active"],
        ["3-AA-88432", "Isuzu FSR", "2023", "Tariku Lemma", "84200", "Active"],
        ["3-AA-64017", "Sinotruk Howo", "2019", "Genet Alemayehu", "455100", "Active"],
        ["3-AA-39126", "Volvo FH", "2021", "Fikadu Assefa", "268700", "In repair"],
        ["3-AA-91873", "Isuzu FSR", "2023", "Mulu Tsegaye", "73100", "Active"],
    ]
    for r_idx, row in enumerate(fleet_rows, 4):
        for c_idx, val in enumerate(row, 1):
            ws.cell(row=r_idx, column=c_idx, value=val)
    # Ragged/short row.
    for c_idx, val in enumerate(["3-AA-99001", "Volvo FH", "2022", "N/A"], 1):
        ws.cell(row=10, column=c_idx, value=val)

    fuel = wb.create_sheet("Fuel Q4")
    for c_idx, h in enumerate(["Plate", "Oct (L)", "Nov (L)", "Dec (L)", "Total"], 1):
        fuel.cell(row=1, column=c_idx, value=h)
    for r_idx, row in enumerate(
        [
            ["3-AA-77241", "3665", "3985", "2739"],
            ["3-AA-56210", "3576", "3815", "2624"],
            ["3-AA-88432", "2683", "2106", "3370"],
        ],
        2,
    ):
        for c_idx, val in enumerate(row, 1):
            fuel.cell(row=r_idx, column=c_idx, value=val)
        # Formula without a cached value (openpyxl writes no cached result).
        fuel.cell(row=r_idx, column=5, value=f"=SUM(B{r_idx}:D{r_idx})")

    hidden = wb.create_sheet("hidden_notes")
    hidden["A1"] = "ACTIVE"
    hidden["A3"] = "Truck 3-AA-77241 gearbox failed twice this year"
    hidden["A5"] = "Hidden sheet content - should not be indexed"
    hidden.sheet_state = "hidden"
    path.parent.mkdir(parents=True, exist_ok=True)
    wb.save(path)


def build_budget_xlsx_as_pdf(path: Path) -> None:
    wb = Workbook()
    ws = wb.active
    ws.title = "Budget 2027"
    ws["A1"] = "ZAGWE FREIGHT - 2027 BUDGET (internal)"
    ws["A3"] = "Department"
    ws["B3"] = "Plan ETB"
    ws["C3"] = "Owner"
    rows = [
        ("Operations", 18400000, "Hanna Tesfaye"),
        ("Maintenance", 7200000, "Dire Dawa Diesel Works"),
        ("IT", 3100000, "Nardos Fikru"),
        ("HR", 1200000, "Meron Haile"),
    ]
    for i, (dept, amt, owner) in enumerate(rows, 4):
        ws.cell(row=i, column=1, value=dept)
        ws.cell(row=i, column=2, value=amt)
        ws.cell(row=i, column=3, value=owner)
    ws2 = wb.create_sheet("Notes")
    ws2["A1"] = "Project Bale budget is managed under Operations."
    path.parent.mkdir(parents=True, exist_ok=True)
    # Save as xlsx bytes but with a .pdf filename: content sniffing should detect it.
    buf = io.BytesIO()
    wb.save(buf)
    path.write_bytes(buf.getvalue())


def build_text_pdf(path: Path, title: str, sections: list[tuple[str, str]], table_rows: list[list[str]] | None = None) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    styles = getSampleStyleSheet()
    h = ParagraphStyle("H", parent=styles["Heading1"], fontSize=16, leading=20)
    h2 = ParagraphStyle("H2", parent=styles["Heading2"], fontSize=12, leading=15)
    body = ParagraphStyle("B", parent=styles["BodyText"], fontSize=9.5, leading=13)
    doc = SimpleDocTemplate(str(path), pagesize=A4, leftMargin=2 * cm, rightMargin=2 * cm, topMargin=2 * cm, bottomMargin=2 * cm, title=title)
    flow = [Paragraph(title, h), Spacer(1, 0.4 * cm)]
    for heading, text in sections:
        flow.append(Paragraph(heading, h2))
        for para in text.split("\n\n"):
            if para.strip():
                flow.append(Paragraph(para.replace("&", "&amp;"), body))
        flow.append(Spacer(1, 0.2 * cm))
    if table_rows:
        t = Table(table_rows, repeatRows=1)
        t.setStyle(
            TableStyle(
                [
                    ("GRID", (0, 0), (-1, -1), 0.4, colors.grey),
                    ("BACKGROUND", (0, 0), (-1, 0), colors.lightgrey),
                    ("FONTSIZE", (0, 0), (-1, -1), 7.5),
                ]
            )
        )
        flow.append(t)
    doc.build(flow)


def build_newsletter_three_column(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    c = canvas.Canvas(str(path), pagesize=A4)
    width, height = A4
    c.setFont("Helvetica-Bold", 16)
    c.drawString(2 * cm, height - 2.2 * cm, "The Zagwe Monthly - November 2026")
    columns = [
        (
            "STAFF NEWS",
            "Hanna Tesfaye joined as Fleet Manager on 1 October 2026. "
            "She replaces Yonas Girma, who moved to lead the new Mekelle depot. "
            "Hanna reports to Meron Haile.",
        ),
        (
            "SAFETY CORNER",
            "Drivers must rest 50 minutes after every 4.5 hours of driving. "
            "The policy owner is Meron Haile (HR). "
            "Report any incident within 24 hours to the dispatch desk.",
        ),
        (
            "OPERATIONS",
            "Q4 on-time delivery reached 93%. "
            "The new Dire Dawa workshop opened in October. "
            "Fleet utilisation averaged 81%.",
        ),
    ]
    col_w = (width - 4 * cm) / 3
    for i, (heading, text) in enumerate(columns):
        x = 2 * cm + i * col_w
        y = height - 4 * cm
        c.setFont("Helvetica-Bold", 10)
        c.drawString(x, y, heading)
        y -= 0.6 * cm
        c.setFont("Helvetica", 9)
        for line in textwrap.wrap(text, width=34):
            c.drawString(x, y, line)
            y -= 0.45 * cm
    c.showPage()
    c.save()


def make_gray_noise_page(width: int, height: int, page_no: int, doc_no: int, rng_local: random.Random) -> Image.Image:
    img = Image.new("L", (width, height), 242)
    # Light scanner noise.
    noise = Image.effect_noise((width, height), 28).convert("L")
    img = Image.blend(img, noise, 0.10)
    draw = ImageDraw.Draw(img)
    f_title = font(34, True)
    f_body = font(22)
    f_small = font(18)
    draw.text((90, 70), f"FIELD LOGBOOK - VOLUME {doc_no:02d}", fill=35, font=f_title)
    draw.text((90, 125), f"Page {page_no}", fill=55, font=f_small)
    y = 190
    for i in range(30):
        line = (
            f"{rng_local.choice(['2026-09-', '2026-10-', '2026-11-'])}{rng_local.randint(10, 28):02d} "
            f"Truck {rng_local.choice(TRUCKS)} "
            f"{rng_local.choice(['loaded at depot', 'departed Addis', 'customs check Galafi', 'arrived Dire Dawa', 'fuel stop Awash', 'driver rest'])} "
            f"odo {rng_local.randint(80000, 480000)} km"
        )
        draw.text((90, y), line, fill=45, font=f_body)
        y += 42
        if y > height - 110:
            break
    # A few ruled table lines.
    for i in range(4):
        draw.line((80, height - 220 + i * 40, width - 80, height - 220 + i * 40), fill=140, width=2)
    # Slight skew/blur to make it scan-like.
    img = img.rotate(rng_local.uniform(-0.6, 0.6), resample=Image.BICUBIC, fillcolor=242)
    img = img.filter(ImageFilter.GaussianBlur(0.4))
    return img


def build_scanned_pdf(path: Path, doc_no: int, pages: int, seed_offset: int = 0) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    local = random.Random(SEED + doc_no * 97 + seed_offset)
    images = []
    for p in range(1, pages + 1):
        images.append(make_gray_noise_page(1240, 1754, p, doc_no, local))
    images[0].save(
        path,
        "PDF",
        resolution=150.0,
        save_all=True,
        append_images=images[1:],
        quality=72,
        optimize=True,
    )


def build_contract_scan(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    img = Image.new("RGB", (1240, 1754), (250, 250, 248))
    draw = ImageDraw.Draw(img)
    lines = [
        ("SERVICE CONTRACT No. ZF-C-2027-009", 38, True, 90),
        ("Between Zagwe Freight PLC and Abyssinia Coffee Export", 28, False, 170),
        ("Effective: 15 October 2026    Term: 24 months", 26, False, 230),
        ("Rate: ETB 7.10 per tonne-km", 26, False, 310),
        ("Late delivery penalty: 3% of shipment fee per day, capped at 12%.", 26, False, 370),
        ("Payment terms: 30 days from invoice.", 26, False, 450),
        ("Signed for Zagwe: Yonas Girma, CEO", 26, False, 1100),
        ("Signed for Client: Liya Mengistu", 26, False, 1160),
    ]
    for text, size, bold, y in lines:
        draw.text((90, y), text, fill=(25, 25, 25), font=font(size, bold))
    img = img.rotate(-0.4, resample=Image.BICUBIC, fillcolor=(250, 250, 248))
    img = img.filter(ImageFilter.GaussianBlur(0.3))
    img.save(path, "PDF", resolution=150.0, quality=85)


def build_encrypted_pdf(path: Path) -> None:
    tmp = path.with_suffix(".plain.pdf")
    build_text_pdf(
        tmp,
        "CONFIDENTIAL SALARY SCHEDULE 2027",
        [
            ("Pay bands", "Driver base salary ETB 18,500 per month.\n\nSenior dispatcher salary ETB 27,000 per month.\n\nFleet Manager salary ETB 46,000 per month."),
            ("Notes", "This document is password protected. Password: zagwe2026."),
        ],
    )
    reader = PdfReader(str(tmp))
    writer = PdfWriter()
    for page in reader.pages:
        writer.add_page(page)
    writer.encrypt("zagwe2026")
    with path.open("wb") as f:
        writer.write(f)
    tmp.unlink()


def build_receipt_image(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    img = Image.new("RGB", (1240, 1600), (248, 246, 238))
    draw = ImageDraw.Draw(img)
    lines = [
        ("DIRE DAWA DIESEL WORKS", 44, True, 80),
        ("REPAIR RECEIPT #A-2091", 34, True, 150),
        ("Date: 03/11/2026", 30, False, 230),
        ("Truck plate: 3-AA-77241", 30, False, 300),
        ("Gearbox replacement     ETB 281,500", 32, False, 400),
        ("Labour                  ETB 31,250", 32, False, 470),
        ("TOTAL                   ETB 312,750", 38, True, 560),
        ("Approved by: Hanna Tesfaye", 28, False, 650),
        ("VAT included. Thank you for your business.", 24, False, 710),
    ]
    for text, size, bold, y in lines:
        draw.text((90, y), text, fill=(20, 20, 20), font=font(size, bold))
    img = img.rotate(0.5, resample=Image.BICUBIC, fillcolor=(248, 246, 238))
    img = img.filter(ImageFilter.GaussianBlur(0.3))
    img.save(path, "JPEG", quality=92)


def build_whiteboard_image(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    img = Image.new("RGB", (1600, 1100), (240, 242, 238))
    draw = ImageDraw.Draw(img)
    noise = Image.effect_noise((1600, 1100), 18).convert("RGB")
    img = Image.blend(img, noise, 0.05)
    draw = ImageDraw.Draw(img)
    f1 = ImageFont.truetype(FONT_BOLD, 66)
    f2 = ImageFont.truetype(FONT_REGULAR, 44)
    draw.text((80, 70), "2027 PLAN - WHITEBOARD", fill=(20, 40, 90), font=f1)
    draw.text((80, 210), "Project Bale: 4.2M ETB, lead Meron", fill=(20, 20, 120), font=f2)
    draw.text((80, 300), "Add 6 Volvo FH trucks", fill=(20, 20, 20), font=f2)
    draw.text((80, 390), "Open Dire Dawa depot Q2", fill=(20, 20, 20), font=f2)
    draw.text((80, 480), "Fleet size at year end: 34 trucks", fill=(20, 20, 20), font=f2)
    draw.line((80, 600, 1400, 600), fill=(120, 120, 120), width=5)
    draw.text((80, 640), "Owner: Hanna Tesfaye  |  Review: 15 Jan", fill=(90, 20, 20), font=f2)
    img = img.rotate(-1.2, resample=Image.BICUBIC, fillcolor=(240, 242, 238))
    img.save(path, "PNG", optimize=True)


def build_scanned_logbooks(scan_dir: Path) -> None:
    for i in range(1, 7):
        build_scanned_pdf(scan_dir / f"logbook_vol{i:02d}.pdf", i, pages=10)


def build_clients_csv(path: Path, target_bytes: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    header = "Client;Contact;City;Credit limit;Since\r\n"
    special = [
        'Abyssinia Coffee Export;Liya Mengistu;Addis Ababa;2.500.000,00;12/03/2021\r\n',
        'Rift Valley Flowers;"Getachew; Abel";Ziway;900.000,00;2022-07-01\r\n',
        'Blue Nile Textiles;Sara Ahmed;Bahir Dar;;Jan 2024\r\n',
        'abyssinia coffee exp.;L. Mengistu;Addis;;\r\n',
        'Café Lalibela;Ruth;Dire Dawa;150.000,00;05/11/2025;extra_column\r\n',
    ]
    with path.open("wb") as f:
        f.write(header.encode("ascii"))
        for line in special:
            f.write(line.encode("cp1252"))
        size = f.tell()
        idx = 0
        while size < target_bytes:
            client = CLIENTS[idx % len(CLIENTS)]
            contact = f"Contact {idx % 97}"
            city = ["Addis Ababa", "Adama", "Bahir Dar", "Dire Dawa", "Mekelle"][idx % 5]
            line = f"{client};{contact};{city};{idx * 137 % 3000000},00;{2021 + idx % 5}-{1 + idx % 12:02d}-{1 + idx % 28:02d}\r\n"
            b = line.encode("cp1252")
            f.write(b)
            size += len(b)
            idx += 1


def build_mailbox(path: Path, target_bytes: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("wb") as f:
        idx = 0
        size = 0
        while size < target_bytes:
            sender = f"sender{idx % 37}@zagwe.example"
            subject = f"Shipment update SH-{8000 + idx % 1300} / depot note"
            body = (
                f"Message {idx}\n"
                f"Truck {TRUCKS[idx % len(TRUCKS)]} arrived at {ROUTES[idx % len(ROUTES)]} depot.\n"
                f"Load was {3000 + idx * 7 % 22000} kg. Reference SH-{8000 + idx % 1300}.\n"
                f"Awaiting paperwork from {CLIENTS[idx % len(CLIENTS)]}.\n"
            )
            msg = (
                f"From {sender} Mon Nov {1 + idx % 28:02d} 10:{idx % 60:02d}:00 2026\n"
                f"From: {sender}\n"
                f"To: dispatch@zagwe.example\n"
                f"Subject: {subject}\n"
                f"Date: Mon, {1 + idx % 28:02d} Nov 2026 10:{idx % 60:02d}:00 +0300\n"
                f"Message-ID: <msg-{idx}@zagwe.example>\n"
                "\n"
                + body
                + "\n"
            ).encode("utf-8")
            f.write(msg)
            size += len(msg)
            idx += 1


def build_eml(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    eml = (
        "From: Hanna Tesfaye <hanna@zagwe.example>\r\n"
        "To: Yonas Girma <yonas@zagwe.example>\r\n"
        "Subject: RE: RE: FW: penalty notice SH-9471\r\n"
        "Date: Wed, 18 Nov 2026 17:45:00 +0300\r\n"
        "MIME-Version: 1.0\r\n"
        'Content-Type: multipart/mixed; boundary="===============9471000000000000000=="\r\n\r\n'
        "--===============9471000000000000000==\r\n"
        'Content-Type: text/plain; charset="utf-8"\r\n'
        "Content-Transfer-Encoding: quoted-printable\r\n\r\n"
        "Yonas,\r\n\r\n"
        "SH-9471 arrived today, 4 days past the promised date of 12 November. "
        "Under the contract that is a 3% penalty per day on a fee of ETB 150,000. "
        "The attached calculation shows the total.\r\n\r\n"
        "Hanna\r\n\r\n"
        "> On Tue, Yonas wrote:\r\n> Why is Liya calling me?\r\n\r\n"
        "--\r\nThis email is confidential.\r\n\r\n"
        "--===============9471000000000000000==\r\n"
        'Content-Type: text/csv; charset="utf-8"\r\n'
        'Content-Transfer-Encoding: 7bit\r\n'
        'Content-Disposition: attachment; filename="penalty_calc.csv"\r\n\r\n'
        "item,etb\r\nfee,150000\r\npenalty,18000\r\n\r\n"
        "--===============9471000000000000000==--\r\n"
    )
    path.write_bytes(eml.encode("utf-8"))


def build_zip(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    inner_buf = io.BytesIO()
    with zipfile.ZipFile(inner_buf, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("notes/region.txt", "Northern region depot: Mekelle. Manager: Selam Tesfaye.\n")
        z.writestr("notes/summary.txt", "Nested archive summary: 2027 expansion plan approved.\n")
    with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("2026/summary.txt", "2026 revenue: ETB 141 million. Fleet size at year end: 31 trucks.\n")
        z.writestr("nested/archive_inner.zip", inner_buf.getvalue())
        # A ~1 MiB note file exercises larger archive extraction.
        z.writestr("2026/dispatch_notes.txt", ("Depot note: check tyre pressure and customs paperwork.\n" * 16000))


def build_shipments_xlsx(path: Path, rows: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    wb = xlsxwriter.Workbook(str(path), {"constant_memory": True})
    ws = wb.add_worksheet("Shipments")
    headers = ["Ref", "Date", "Client", "Route", "Truck", "Driver", "Kg", "ETB", "Remarks"]
    ws.write_row(0, 0, headers)
    start = date(2026, 1, 1)
    for i in range(rows):
        r = i + 1
        ref = f"SH-{50000 + i}"
        d = start + timedelta(days=i % 365)
        ws.write_row(
            r,
            0,
            [
                ref,
                d.isoformat(),
                CLIENTS[i % len(CLIENTS)],
                ROUTES[i % len(ROUTES)],
                TRUCKS[i % len(TRUCKS)],
                DRIVERS[i % len(DRIVERS)],
                3000 + (i * 137) % 22000,
                20000 + (i * 7919) % 180000,
                REMARKS[i % len(REMARKS)],
            ],
        )
    wb.close()


def build_api_dump(path: Path) -> None:
    tickets = []
    for i in range(400):
        tickets.append(
            {
                "id": f"TKT-{i}",
                "title": f"Portal issue #{i}",
                "assignee": {"name": "Nardos Fikru" if i % 3 == 0 else "Selam Tesfaye", "team": "IT"},
                "project": "Bale" if i % 4 == 0 else "Internal",
                "priority": ["low", "medium", "high"][i % 3],
                "comments": f"Investigating sync failure {i}",
            }
        )
    write_text(path, json.dumps({"tickets": tickets}, indent=2) + "\n")


def build_dispatch_log(path: Path, bytes_target: int = 600_000) -> None:
    lines = []
    base = datetime(2026, 11, 1, 0, 0, 0)
    i = 0
    size = 0
    with path.open("w", encoding="utf-8") as f:
        while size < bytes_target:
            ts = base + timedelta(seconds=i * 7)
            line = (
                f"{ts.strftime('%Y-%m-%d %H:%M:%S')} "
                f"{['INFO', 'WARN', 'ERROR'][i % 3]} dispatch "
                f"truck={TRUCKS[i % len(TRUCKS)]} ref=SH-{9000 + i % 90} "
                f'msg="{"gps ping" if i % 5 else "engine fault P0700"}"\n'
            )
            f.write(line)
            size += len(line.encode())
            i += 1


def build_log_filler(path: Path, target_bytes: int) -> None:
    """Write the telematics log last so the total corpus size hits the target."""
    path.parent.mkdir(parents=True, exist_ok=True)
    base = datetime(2026, 1, 1, 0, 0, 0)
    i = 0
    written = 0
    with path.open("w", encoding="utf-8") as f:
        while written < target_bytes:
            ts = base + timedelta(seconds=i * 3)
            line = (
                f"{ts.strftime('%Y-%m-%dT%H:%M:%S')}Z "
                f"truck={TRUCKS[i % len(TRUCKS)]} driver={DRIVERS[i % len(DRIVERS)]} "
                f"lat={9.0 + (i % 500) / 100:.2f} lon={38.0 + (i % 900) / 100:.2f} "
                f"speed={40 + i % 55} km/h fuel={12 + i % 80}L ref=SH-{9000 + i % 600}\n"
            )
            b = line.encode("utf-8")
            if written + len(b) > target_bytes:
                break
            f.write(line)
            written += len(b)
            i += 1


def write_eval(out: Path) -> None:
    questions = [
        {
            "q": "Who is the current Fleet Manager?",
            "answer": "Hanna Tesfaye (since 1 October 2026). She replaced Yonas Girma.",
        },
        {
            "q": "How many annual leave days do drivers get?",
            "answer": "24 working days (v4.0). The 18-day v3.0 draft is outdated.",
        },
        {
            "q": "Why was SH-9471 late and who repaired the truck?",
            "answer": "Gearbox failure on 3-AA-77241; Dire Dawa Diesel Works.",
        },
        {
            "q": "What did the gearbox repair cost?",
            "answer": "ETB 312,750 (scanned receipt).",
        },
        {
            "q": "What is the penalty on SH-9471?",
            "answer": "3% per day x 4 days = 12% of 150,000 = ETB 18,000.",
        },
        {
            "q": "Who leads Project Bale and what is its budget?",
            "answer": "Meron Haile; ETB 4.2M (speaker notes / whiteboard).",
        },
        {
            "q": "Who drives truck 3-AA-77241?",
            "answer": "Jemal Nuri.",
        },
        {
            "q": "Q4 2026 revenue?",
            "answer": "ETB 52.7 million.",
        },
    ]
    write_text(out / "eval" / "questions.json", json.dumps(questions, indent=2) + "\n")
    traps = """# Do not ingest this folder as production data
All data is fictional and generated deterministically.

- `archive_2025/scans/logbook_vol*.pdf`, `legal/scan_contract_*.pdf`,
  `finance/IMG_*.jpg`, `operations/whiteboard_photo.png`: image-only/scanned,
  need OCR.
- `legal/corrupted_nda.pdf`, `it/empty.docx`, `it/broken_export.json`: should
  fail or partly parse without crashing the batch.
- `legal/salary_locked.pdf`: encrypted, password `zagwe2026`.
- `finance/budget.pdf`: really an XLSX (detect by content).
- `mail/attachment_duplicate.pdf`: exact duplicate of
  `finance/Q4_2026_operations_report.pdf`.
- `mail/RE_penalty_notice.eml`: MIME email with a CSV attachment;
  `archive_2025/mailbox_2026.mbox`: large mbox with many messages.
- `mail/archive_2026.zip`: nested archive (`nested/archive_inner.zip`).
- `operations/clients_export.csv`: cp1252, semicolons, ragged row, duplicate
  client.
- `operations/NOTES`: no extension.
- `operations/fleet register.xlsx`: merged title, blank row, mixed types,
  hidden sheet `hidden_notes`, formulas without cached values.
- `website/about.html`: ignore script, nav, footer and hidden draft text.
- `hr/` and `hr/old/`: conflicting policy versions; one Amharic file; one legacy
  `.doc`.
- `hr/newsletter_three_column.pdf`: check three-column reading order.
- `archive_2025/telematics_2026.log`, `shipments_master_2026.xlsx`,
  `clients_export.csv`, `mailbox_2026.mbox`: large-file/streaming/OCR-limit
  stress tests.
"""
    write_text(out / "eval" / "parser_traps.md", traps)


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", default="testdata/messy_company_data_100MB")
    ap.add_argument("--target-mib", type=float, default=100.0)
    args = ap.parse_args()

    out = Path(args.out)
    corpus = out / "corpus"
    if out.exists():
        shutil.rmtree(out)
    corpus.mkdir(parents=True)

    # --- HR / policies ---
    build_docx(
        corpus / "hr" / "leave_policy_v4.0_FINAL.docx",
        "Driver Leave & Travel Policy",
        "Version 4.0 (current) - effective 1 January 2027. Owner: Meron Haile.",
        24,
    )
    build_docx(
        corpus / "hr" / "old" / "leave_policy_v3.0_DRAFT.docx",
        "Driver Leave Policy",
        "Version 3.0 (draft) - 2025. Owner: Samuel Bekele.",
        18,
    )
    old_doc_candidates = [
        Path("testdata/messy_company_data_50MB/messy_company_data/corpus/hr/old/memo_2023.doc"),
        Path("messy_company_data_50MB/messy_company_data/corpus/hr/old/memo_2023.doc"),
    ]
    old_doc = next((p for p in old_doc_candidates if p.exists()), old_doc_candidates[0])
    if old_doc.exists():
        shutil.copyfile(old_doc, corpus / "hr" / "old" / "memo_2024.doc")
    else:
        (corpus / "hr" / "old").mkdir(parents=True, exist_ok=True)
        (corpus / "hr" / "old" / "memo_2024.doc").write_bytes(b"dummy legacy doc placeholder")
    write_text(
        corpus / "hr" / "ማስታወቂያ.txt",
        "ማስታወቂያ\nለሁሉም አሽከርካሪዎች፦ የደህንነት ስልጠና ጥቅምት 12 ቀን በአዳማ ዴፖ ይካሄዳል። አስተባባሪ፦ ሳሙኤል በቀለ።\nSafety training is mandatory.\n",
    )
    build_newsletter_three_column(corpus / "hr" / "newsletter_three_column.pdf")

    # --- strategy / website / IT ---
    build_pptx(corpus / "strategy" / "board_deck_2027.pptx")
    write_text(
        corpus / "website" / "about.html",
        '<html><head><style>.x{color:red}</style><script>var tracking="ignore me";</script></head>'
        '<body><nav>Home | Services | Careers</nav><h1>About Zagwe Freight</h1>'
        '<p>Founded in 2016 by Yonas Girma. We run freight between Addis Ababa and Djibouti.</p>'
        '<div style="display:none">draft: 62 trucks</div>'
        '<div hidden>salary renegotiation pending</div>'
        '<p>Our fleet has <b>34+</b> trucks.</p><footer>Cookie settings</footer></body></html>\n',
    )
    write_text(
        corpus / "website" / "README.md",
        "# Project Bale\n\nClient tracking portal.\n\n| Role | Person |\n|---|---|\n"
        "| Lead | Meron Haile |\n| Sponsor | Yonas Girma |\n\n```bash\nmake deploy\n```\n\n- [ ] SMS alerts\n- [x] Login page (see TKT-1)\n",
    )
    write_text(
        corpus / "it" / "vendors.xml",
        '<?xml version="1.0"?><vendors>'
        "<vendor><name>Dire Dawa Diesel Works</name><category>Truck maintenance</category><contact>Hanna Tesfaye</contact></vendor>"
        "<vendor><name>EthioFuel &amp; Lube</name><category>Fuel</category><contact>Liya Mengistu</contact></vendor>"
        "</vendors>\n",
    )
    build_api_dump(corpus / "it" / "api_dump.json")
    write_text(corpus / "it" / "broken_export.json", '{"invoices":[{"no":"INV-9101","client":"Rift Valley Flowers","amount":84000},\n{"no":"INV-9102","amount":\n')
    (corpus / "it" / "empty.docx").write_bytes(b"")
    build_dispatch_log(corpus / "it" / "dispatch_server.log")

    # --- operations ---
    write_text(corpus / "operations" / "NOTES", "call Almaz re: insurance renewal for 3-AA-77241, expires 31 Dec 2027\n")
    write_text(
        corpus / "operations" / "chat_export.txt",
        "[02/11/26, 6:14] Jemal: gear stuck near Mille\n"
        "[02/11/26, 6:20] Hanna: ok sending Dire Dawa Diesel Works\n"
        "[02/11/26, 6:21] Hanna: <Media omitted>\n"
        "[02/11/26, 9:02] Meron: did u tell liya? coffee will b late\n"
        "[02/11/26, 9:05] Hanna: yes, 4 days maybe\n",
    )
    write_text(
        corpus / "operations" / "shipments.tsv",
        "id\tclient\tdeparted\tarrived\tnote\n"
        "SH-9471\tAbyssinia Coffee Export\t2026-11-08\t2026-11-16\tdelayed, gearbox failure on 3-AA-77241\n"
        "SH-9472\tRift Valley Flowers\t2026-11-09\t\tdelayed, customs hold at Galafi\n"
        "SH-9473\tBlue Nile Textiles\t2026-11-10\t2026-11-12\tok\n",
    )
    build_fleet_register(corpus / "operations" / "fleet register.xlsx")
    build_whiteboard_image(corpus / "operations" / "whiteboard_photo.png")

    # --- finance ---
    build_budget_xlsx_as_pdf(corpus / "finance" / "budget.pdf")
    build_receipt_image(corpus / "finance" / "IMG_20261103_receipt.jpg")
    build_text_pdf(
        corpus / "finance" / "Q4_2026_operations_report.pdf",
        "Q4 2026 Operations Report - Zagwe Freight",
        [
            (
                "Executive summary",
                "Q4 2026 revenue was ETB 52.7 million, compared with ETB 48.2 million in Q3 2026. "
                "On-time delivery reached 93%.\n\nFleet maintenance is handled by Dire Dawa Diesel Works. "
                "The new Dire Dawa workshop opened in October 2026.",
            ),
            (
                "Fleet",
                "The fleet grew to 34 trucks by 31 December 2026. Truck 3-AA-77241 was assigned to Jemal Nuri "
                "and reported a gearbox failure on the Addis-Djibouti route in November.",
            ),
            (
                "Outlook",
                "Management expects Q1 2027 revenue of ETB 45 million. Project Bale remains on schedule.",
            ),
        ],
        table_rows=[
            ["Shipment", "Client", "Route", "Fee (ETB)", "Status"],
            ["SH-9471", "Abyssinia Coffee Export", "Addis-Djibouti", "150,000", "Delayed 4 days"],
            ["SH-9472", "Rift Valley Flowers", "Addis-Djibouti", "90,000", "Customs hold"],
            ["SH-9473", "Blue Nile Textiles", "Addis-Hawassa", "75,000", "On time"],
        ],
    )

    # --- archive PDFs ---
    dispatch_sections = []
    for i in range(1, 21):
        ref = 9460 + i
        dispatch_sections.append(
            (
                f"Section {i}",
                f"Reference SH-{ref}: {CLIENTS[i % len(CLIENTS)]} booked a {ROUTES[i % len(ROUTES)]} movement. "
                f"Truck {TRUCKS[i % len(TRUCKS)]} was assigned to {DRIVERS[i % len(DRIVERS)]}. "
                f"The run finished {5 + i} hours behind plan. Dire Dawa Diesel Works sent a mechanic. "
                + ("Dispatch informed the client by phone. The cargo was inspected and resealed.\n" * 4)
            )
        )
    build_text_pdf(corpus / "archive_2025" / "dispatch_journal_2026.pdf", "Dispatch Journal 2026", dispatch_sections)
    for half in ("H1", "H2"):
        sections = []
        for i in range(1, 21):
            ref = (30000 if half == "H1" else 40000) + i
            sections.append(
                (
                    f"Incident block {i}",
                    f"Reference SH-{ref}: {CLIENTS[i % len(CLIENTS)]} shipment on {ROUTES[i % len(ROUTES)]} "
                    f"with truck {TRUCKS[i % len(TRUCKS)]}. "
                    f"A {['gearbox failure', 'brake fault', 'coolant leak', 'flat tyre'][i % 4]} caused delay. "
                    f"Downtime was {10 + i} hours. Dire Dawa Diesel Works sent a mechanic.\n"
                    + ("The load was inspected and resealed. Finance was asked to review the invoice.\n" * 4)
                )
            )
        build_text_pdf(
            corpus / "archive_2025" / f"incident_reports_2026_{half}.pdf",
            f"Incident Reports 2026 {half}",
            sections,
        )

    build_scanned_logbooks(corpus / "archive_2025" / "scans")
    build_contract_scan(corpus / "legal" / "scan_contract_ZF-C-2027-009.pdf")

    # --- legal failures / encrypted ---
    write_text(corpus / "legal" / "corrupted_nda.pdf", "%PDF-1.4\n% corrupted test file\n")
    build_encrypted_pdf(corpus / "legal" / "salary_locked.pdf")

    # --- mail / archives ---
    build_eml(corpus / "mail" / "RE_penalty_notice.eml")
    shutil.copyfile(
        corpus / "finance" / "Q4_2026_operations_report.pdf",
        corpus / "mail" / "attachment_duplicate.pdf",
    )
    build_zip(corpus / "mail" / "archive_2026.zip")

    # --- large corpora ---
    build_clients_csv(corpus / "operations" / "clients_export.csv", 5 * 1024 * 1024)
    build_mailbox(corpus / "archive_2025" / "mailbox_2026.mbox", 6 * 1024 * 1024)
    build_shipments_xlsx(corpus / "archive_2025" / "shipments_master_2026.xlsx", rows=120_000)

    # --- eval + filler log to hit target total ---
    write_eval(out)

    # Compute everything except the filler log, then size the log to hit target.
    target_bytes = int(args.target_mib * 1024 * 1024)
    current = sum(p.stat().st_size for p in out.rglob("*") if p.is_file())
    log_path = corpus / "archive_2025" / "telematics_2026.log"
    remaining = target_bytes - current
    if remaining < 1024 * 1024:
        raise SystemExit(f"non-log corpus is already {current / 1048576:.1f} MiB; reduce component sizes")
    build_log_filler(log_path, remaining)

    # Manifest.
    files = []
    total = 0
    for p in sorted(out.rglob("*")):
        if p.is_file() and p.name != "manifest.json":
            rel = p.relative_to(out).as_posix()
            size = p.stat().st_size
            total += size
            files.append({"path": rel, "bytes": size, "sha256": sha256_file(p)})
    manifest = {
        "name": "messy_company_data_100MB",
        "seed": SEED,
        "target_bytes": target_bytes,
        "total_bytes": total,
        "total_mib": round(total / 1048576, 3),
        "file_count": len(files),
        "files": files,
    }
    write_text(out / "manifest.json", json.dumps(manifest, indent=2) + "\n")
    write_text(
        out / "README.md",
        "# Messy company test corpus (100 MiB)\n\n"
        "Generated deterministically by `scripts/gen_messy_corpus_100mb.py`. All data is fictional.\n\n"
        f"- Files: {len(files)}\n- Total: {total} bytes ({total / 1048576:.2f} MiB)\n\n"
        "See `eval/parser_traps.md` and `eval/questions.json`. The manifest lists every file with size and SHA-256.\n\n"
        "Regenerate with:\n\n```bash\nuv venv /tmp/corpus_venv\n"
        "uv pip install --python /tmp/corpus_venv/bin/python reportlab python-docx openpyxl xlsxwriter python-pptx pypdf pillow\n"
        "/tmp/corpus_venv/bin/python scripts/gen_messy_corpus_100mb.py --out testdata/messy_company_data_100MB\n```\n",
    )
    print(f"generated {len(files)} files, {total} bytes ({total / 1048576:.2f} MiB) in {out}")


if __name__ == "__main__":
    main()
