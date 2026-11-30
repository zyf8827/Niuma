"""Offline OCR for the ocr_parse tool, executed inside the agent sandbox.

The Go side feeds this file to ``python3 -I - <path>`` on stdin, so it can only rely on what the
sandbox image preinstalls (rapidocr, onnxruntime, pymupdf). It prints recognised text in reading
order to stdout and reports its own errors there too: stderr is sent to /dev/null because
onnxruntime and rapidocr log warnings on it that would otherwise end up in the tool result.
"""

import math
import os
import sys

MAX_PDF_PAGES = 10
PDF_RENDER_DPI = 150
LOW_CONFIDENCE = 0.8
# Boxes whose vertical centres are closer than this multiple of their height share a text row.
ROW_TOLERANCE = 0.6


def cpu_threads():
    """onnxruntime thread count matching the cgroup CPU quota, which os.cpu_count() ignores.

    Left at the default the session starts one thread per host core and oversubscribes the
    container's quota, which slows OCR down by an order of magnitude.
    """
    try:
        with open("/sys/fs/cgroup/cpu.max") as handle:
            quota, period = handle.read().split()
        if quota != "max":
            return max(1, math.ceil(int(quota) / int(period)))
    except (OSError, ValueError):
        pass
    try:
        with open("/sys/fs/cgroup/cpu/cpu.cfs_quota_us") as handle:
            quota = int(handle.read())
        with open("/sys/fs/cgroup/cpu/cpu.cfs_period_us") as handle:
            period = int(handle.read())
        if quota > 0:
            return max(1, math.ceil(quota / period))
    except (OSError, ValueError):
        pass
    return min(os.cpu_count() or 2, 8)


def render_pdf(path):
    """Renders at most MAX_PDF_PAGES pages to PNG bytes so the engine reads them like images."""
    import pymupdf

    with pymupdf.open(path) as doc:
        total = len(doc)
        pages = [(number, page.get_pixmap(dpi=PDF_RENDER_DPI).tobytes("png"))
                 for number, page in enumerate(doc, start=1) if number <= MAX_PDF_PAGES]
    if total > MAX_PDF_PAGES:
        print(f"[提示] PDF 共 {total} 页，只识别了前 {MAX_PDF_PAGES} 页", flush=True)
    return pages


def is_image(path):
    """Header check with the same call the engine uses (PIL.Image.open), so a log or Office
    document gets an actionable message instead of a decoder error."""
    from PIL import Image

    try:
        with Image.open(path):
            return True
    except Exception:
        return False


def join_row(items):
    """Joins one row's boxes; a gap at least one line height wide marks a column boundary."""
    parts = [items[0]["text"]]
    for left, right in zip(items, items[1:]):
        height = min(left["y1"] - left["y0"], right["y1"] - right["y0"]) or 1.0
        parts.append(" | " if right["x0"] - left["x1"] >= height else " ")
        parts.append(right["text"])
    return "".join(parts)


def text_rows(boxes, txts, scores):
    """Groups boxes into horizontal rows read top-to-bottom, left-to-right."""
    items = []
    for box, text, score in zip(boxes, txts, scores):
        xs = [float(point[0]) for point in box]
        ys = [float(point[1]) for point in box]
        items.append({
            "x0": min(xs), "y0": min(ys), "x1": max(xs), "y1": max(ys),
            "text": text, "score": float(score),
        })
    items.sort(key=lambda item: item["y0"] + item["y1"])
    rows = []
    for item in items:
        centre = (item["y0"] + item["y1"]) / 2
        height = item["y1"] - item["y0"]
        if rows:
            row = rows[-1]
            if abs(centre - row["centre"]) <= ROW_TOLERANCE * max(height, row["height"]):
                row["items"].append(item)
                row["centre"] += (centre - row["centre"]) / len(row["items"])
                row["height"] = max(row["height"], height)
                continue
        rows.append({"centre": centre, "height": height, "items": [item]})
    for row in rows:
        row["items"].sort(key=lambda item: item["x0"])
    return rows


def print_page(result, number):
    if result.txts is None:
        if number is not None:
            print("（未识别到文字）", flush=True)
        else:
            print("未识别到任何文字。可能是纯图片、过暗或过模糊，可先裁切、放大或增强对比度后重试。",
                  flush=True)
        return
    rows = text_rows(result.boxes, result.txts, result.scores)
    for row in rows:
        print(join_row(row["items"]), flush=True)
    low = [item for row in rows for item in row["items"] if item["score"] < LOW_CONFIDENCE]
    if low:
        detail = "  ".join(f"“{item['text']}”({item['score']:.2f})" for item in low)
        print(f"[低置信片段，可能识别有误，引用前请复核] {detail}", flush=True)


def main(argv):
    if len(argv) != 2:
        print("用法: python3 - <图片或 PDF 路径>", flush=True)
        return 2
    path = argv[1]
    if not os.path.isfile(path):
        print(f"文件不存在: {path}", flush=True)
        return 2
    with open(path, "rb") as handle:
        is_pdf = handle.read(5) == b"%PDF-"
    if is_pdf:
        pages = render_pdf(path)
        if not pages:
            print("PDF 中没有可识别的页面。", flush=True)
            return 0
    elif is_image(path):
        pages = [(None, path)]
    else:
        print(f"无法识别 {os.path.basename(path)}：不是受支持的图片或 PDF。日志、压缩包、Office 文档等请改用 bash 读取。",
              flush=True)
        return 3

    from rapidocr import RapidOCR

    engine = RapidOCR(params={"EngineConfig.onnxruntime.intra_op_num_threads": cpu_threads()})
    for number, image in pages:
        if number is not None:
            print(f"\n---- 第 {number} 页 ----", flush=True)
        print_page(engine(image), number)
    return 0


if __name__ == "__main__":
    os.dup2(os.open(os.devnull, os.O_WRONLY), 2)
    try:
        sys.exit(main(sys.argv))
    except Exception as exc:  # report on stdout: stderr is already silenced
        print(f"OCR 执行失败: {type(exc).__name__}: {exc}", flush=True)
        sys.exit(1)
