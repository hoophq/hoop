import asyncio
import struct

import numpy as np
import pytest
from raw_image import (
    CONTENT_TYPE,
    FRAME_CONTENT_TYPE,
    FRAME_FULL_SNAPSHOT,
    FRAME_MAGIC,
    FRAME_VERSION,
    HEIGHT_HEADER,
    MAX_BAND_PADDING,
    MAX_DIM,
    MAX_OCR_CHUNK_ROWS,
    MAX_FRAME_PATCHES,
    MAX_RDP_DECODED_PIXELS,
    MAX_RDP_FRAME_PATCHES,
    RDP_FRAME_CONTENT_TYPE,
    RDP_FRAME_MAGIC,
    RDP_FRAME_VERSION,
    RDP_PATCH_COMPRESSED,
    WIDTH_HEADER,
    RawImageError,
    UploadBudget,
    decode_frame_request,
    decode_rdp_frame_request,
    decode_rgba,
    read_bounded_request_body,
    read_exact_request_body,
    upload_reservation_bytes,
    validate_content_type,
    validate_frame_content_type,
    validate_rdp_frame_content_type,
)


class FakeRequest:
    def __init__(self, headers, chunks):
        self.headers = headers
        self._chunks = chunks
        self.streamed = False

    async def stream(self):
        self.streamed = True
        for chunk in self._chunks:
            yield chunk


def read_body(headers, chunks, expected=8):
    request = FakeRequest(headers, chunks)
    return request, asyncio.run(read_exact_request_body(request, expected))


def encode_frame(
    *,
    flags=0,
    patch=(0, 0, 2, 1, bytes(range(8))),
    chunk=(0, 1, 0, 1),
    chunks=None,
):
    chunks = [chunk] if chunks is None else chunks
    x, y, width, height, pixels = patch
    return b"".join(
        (
            struct.pack(
                "<4sHHHH", FRAME_MAGIC, FRAME_VERSION, flags, 1, len(chunks)
            ),
            struct.pack("<HHHHI", x, y, width, height, len(pixels)),
            pixels,
            *(struct.pack("<HHHH", *c) for c in chunks),
        )
    )


def encode_rdp_frame(
    *,
    flags=0,
    patch=(0, 0, 2, 1, 24, False, bytes(range(6))),
    chunk=(0, 1, 0, 1),
    chunks=None,
):
    chunks = [chunk] if chunks is None else chunks
    x, y, width, height, bpp, compressed, pixels = patch
    patch_flags = RDP_PATCH_COMPRESSED if compressed else 0
    return b"".join(
        (
            struct.pack(
                "<4sHHHH",
                RDP_FRAME_MAGIC,
                RDP_FRAME_VERSION,
                flags,
                1,
                len(chunks),
            ),
            struct.pack(
                "<HHHHHHI",
                x,
                y,
                width,
                height,
                bpp,
                patch_flags,
                len(pixels),
            ),
            pixels,
            *(struct.pack("<HHHH", *c) for c in chunks),
        )
    )


# Both resident-frame formats share the OCR chunk rules.
FRAME_FORMATS = [
    pytest.param(encode_frame, decode_frame_request, "resident", id="rgba-v1"),
    pytest.param(encode_rdp_frame, decode_rdp_frame_request, "RDP", id="rdp-v2"),
]


def split_bands(bands, max_rows, pad):
    """libhoop rdp-guard bands.rs split_bands, as (win_y0, win_y1, own_y0, own_y1)."""
    chunks = []
    for y0, y1 in bands:
        if y1 - y0 <= max_rows + pad:
            chunks.append((y0, y1, y0, y1))
            continue
        y = y0
        while y < y1:
            own_y1 = min(y + max_rows, y1)
            chunks.append((max(y - pad, y0), min(own_y1 + pad, y1), y, own_y1))
            y = own_y1
    return chunks


def densest_bands(height, pad):
    """The most dirty bands the guard can hold: a one-row rect padded at the
    top, then one-row rects padded on both sides with one clean row between
    bands (DirtyBands merges touching ones), and a band cut at the bottom."""
    bands = [(0, pad + 1)]
    y = pad + 2
    while y + 2 * pad + 1 <= height:
        bands.append((y, y + 2 * pad + 1))
        y += 2 * pad + 2
    if y < height:
        bands.append((y, height))
    return bands


@pytest.mark.parametrize(("encode", "decode", "label"), FRAME_FORMATS)
@pytest.mark.parametrize(
    "bands",
    [
        # Disjoint dirty bands, one of them split.
        [(0, 40), (100, 900), (1000, 1100)],
        # A full-frame repaint: the most split chunks.
        [(0, MAX_DIM)],
        densest_bands(MAX_DIM, MAX_BAND_PADDING),
    ],
)
def test_decode_accepts_ocr_chunks_the_guard_produces(encode, decode, label, bands):
    chunks = split_bands(bands, MAX_OCR_CHUNK_ROWS, MAX_BAND_PADDING)

    frame = decode(encode(chunks=chunks), 2, MAX_DIM)

    assert [(c.win_y0, c.win_y1, c.own_y0, c.own_y1) for c in frame.chunks] == chunks


@pytest.mark.parametrize(("encode", "decode", "label"), FRAME_FORMATS)
def test_decode_rejects_chunk_count_over_the_layout_bound_before_reading_chunks(
    encode, decode, label
):
    body = bytearray(encode(chunks=[]))
    struct.pack_into("<H", body, 10, 0xFFFF)

    with pytest.raises(
        RawImageError,
        match=rf"^{label} OCR chunk count 65535 exceeds 2 for frame height 1$",
    ):
        decode(body, 2, 1)


@pytest.mark.parametrize(("encode", "decode", "label"), FRAME_FORMATS)
def test_decode_rejects_one_chunk_per_row(encode, decode, label):
    chunks = [(row, row + 1, row, row + 1) for row in range(MAX_DIM)]

    with pytest.raises(
        RawImageError,
        match=rf"^{label} OCR chunk count {MAX_DIM} exceeds 187 for frame height {MAX_DIM}$",
    ):
        decode(encode(chunks=chunks), 2, MAX_DIM)


@pytest.mark.parametrize(("encode", "decode", "label"), FRAME_FORMATS)
@pytest.mark.parametrize(
    "chunks",
    [
        [(0, 2, 0, 2), (0, 2, 0, 2)],  # the same rows twice
        [(0, 2, 1, 2), (0, 2, 0, 1)],  # descending
    ],
)
def test_decode_rejects_ocr_chunks_that_own_rows_twice_or_out_of_order(
    encode, decode, label, chunks
):
    with pytest.raises(RawImageError, match=f"^{label} OCR chunks must own disjoint"):
        decode(encode(chunks=chunks), 2, 2)


@pytest.mark.parametrize(("encode", "decode", "label"), FRAME_FORMATS)
def test_decode_rejects_full_frame_windows(encode, decode, label):
    # Rows owned once, as a full-frame split owns them, but every window is
    # the whole frame.
    chunks = [
        (0, MAX_DIM, y, y + MAX_OCR_CHUNK_ROWS)
        for y in range(0, MAX_DIM, MAX_OCR_CHUNK_ROWS)
    ]
    assert len(chunks) == 16

    with pytest.raises(
        RawImageError,
        match=rf"^{label} OCR chunk window extends its owned rows by more than "
        rf"{MAX_BAND_PADDING}$",
    ):
        decode(encode(chunks=chunks), 2, MAX_DIM)


def test_decode_rgba_is_zero_copy_top_down_view():
    body = bytes(range(24))
    image = decode_rgba(body, "3", "2")

    assert image.shape == (2, 3, 4)
    assert image.dtype == np.uint8
    assert image[0, 0].tolist() == [0, 1, 2, 3]
    assert image[1, 0].tolist() == [12, 13, 14, 15]
    assert image.base is not None


def test_decode_rgba_accepts_streamed_bytearray_without_copy():
    body = bytearray(range(8))
    image = decode_rgba(body, "2", "1")

    image[0, 0, 0] = 42
    assert body[0] == 42


@pytest.mark.parametrize(
    ("width", "height", "message"),
    [
        (None, "1", f"missing {WIDTH_HEADER} header"),
        ("1", None, f"missing {HEIGHT_HEADER} header"),
        ("abc", "1", f"invalid {WIDTH_HEADER} header"),
        ("0", "1", f"{WIDTH_HEADER} must be in [1, {MAX_DIM}]"),
        (str(MAX_DIM + 1), "1", f"{WIDTH_HEADER} must be in [1, {MAX_DIM}]"),
    ],
)
def test_decode_rgba_rejects_invalid_geometry(width, height, message):
    with pytest.raises(RawImageError, match=rf"^{message.replace('[', r'\[').replace(']', r'\]')}$"):
        decode_rgba(b"", width, height)


def test_decode_rgba_requires_exact_body_length():
    with pytest.raises(RawImageError, match="got 7, expected 8"):
        decode_rgba(b"1234567", "2", "1")
    with pytest.raises(RawImageError, match="got 9, expected 8"):
        decode_rgba(b"123456789", "2", "1")


@pytest.mark.parametrize(
    "content_type",
    [
        CONTENT_TYPE,
        CONTENT_TYPE.upper(),
        f"{CONTENT_TYPE}; charset=binary",
    ],
)
def test_raw_content_type_accepts_declared_media_type(content_type):
    validate_content_type(content_type)


@pytest.mark.parametrize("content_type", [None, "", "text/plain", "image/bmp"])
def test_raw_content_type_rejects_missing_or_wrong_media_type(content_type):
    with pytest.raises(
        RawImageError, match=rf"^content-type must be {CONTENT_TYPE}$"
    ):
        validate_content_type(content_type)


def test_raw_body_streams_exact_declared_length():
    request, body = read_body({"content-length": "8"}, [b"123", b"45678"])

    assert request.streamed
    assert body == b"12345678"


def test_raw_body_rejects_excess_despite_matching_content_length():
    request = FakeRequest({"content-length": "8"}, [b"123456789"])

    with pytest.raises(RawImageError, match="got at least 9, expected 8"):
        asyncio.run(read_exact_request_body(request, 8))


def test_raw_body_rejects_mixed_length_and_transfer_encoding_before_read():
    request = FakeRequest(
        {"content-length": "8", "transfer-encoding": "chunked"},
        [b"12345678"],
    )

    with pytest.raises(
        RawImageError,
        match="content-length and transfer-encoding cannot both be set",
    ):
        asyncio.run(read_exact_request_body(request, 8))
    assert not request.streamed


def test_raw_body_streams_exact_unknown_length():
    request, body = read_body({}, [b"12", b"345678"])

    assert request.streamed
    assert body == b"12345678"


@pytest.mark.parametrize(
    ("chunks", "message"),
    [
        ([b"1234567"], "got 7, expected 8"),
        ([b"1234", b"56789"], "got at least 9, expected 8"),
    ],
)
def test_raw_body_rejects_invalid_unknown_length(chunks, message):
    with pytest.raises(RawImageError, match=message):
        asyncio.run(read_exact_request_body(FakeRequest({}, chunks), 8))



def test_decode_frame_request_returns_zero_copy_patch_and_chunk_geometry():
    body = bytearray(encode_frame())
    frame = decode_frame_request(body, 2, 1)

    assert frame.flags == 0
    assert len(frame.patches) == 1
    assert frame.patches[0].rgba.tolist() == list(range(8))
    assert frame.chunks[0].win_y0 == 0
    assert frame.chunks[0].own_y1 == 1
    frame.patches[0].rgba[0] = 42
    assert 42 in body




def test_decode_frame_request_accepts_update_without_ocr_chunks():
    pixels = bytes(range(8))
    body = b"".join(
        (
            struct.pack("<4sHHHH", FRAME_MAGIC, FRAME_VERSION, 0, 1, 0),
            struct.pack("<HHHHI", 0, 0, 2, 1, len(pixels)),
            pixels,
        )
    )

    frame = decode_frame_request(body, 2, 1)

    assert len(frame.patches) == 1
    assert frame.chunks == ()

@pytest.mark.parametrize(
    ("body", "message"),
    [
        (b"", "shorter than its header"),
        (
            struct.pack("<4sHHHH", b"BAD!", FRAME_VERSION, 0, 1, 1),
            "invalid resident frame magic",
        ),
        (
            struct.pack("<4sHHHH", FRAME_MAGIC, FRAME_VERSION + 1, 0, 1, 1),
            "unsupported resident frame version",
        ),
        (
            struct.pack("<4sHHHH", FRAME_MAGIC, FRAME_VERSION, 2, 1, 1),
            "invalid resident frame flags",
        ),
        (encode_frame() + b"x", "trailing bytes"),
        (
            encode_frame(patch=(1, 0, 2, 1, bytes(range(8)))),
            "outside the framebuffer",
        ),
        (
            encode_frame(chunk=(0, 1, 1, 1)),
            "invalid resident OCR chunk geometry",
        ),
    ],
)
def test_decode_frame_request_rejects_invalid_wire_data(body, message):
    with pytest.raises(RawImageError, match=message):
        decode_frame_request(body, 2, 1)

def test_decode_frame_request_rejects_excess_patch_work_before_pixels():
    body = struct.pack(
        "<4sHHHH",
        FRAME_MAGIC,
        FRAME_VERSION,
        0,
        MAX_FRAME_PATCHES + 1,
        0,
    )

    with pytest.raises(
        RawImageError,
        match=rf"^resident frame patch count exceeds {MAX_FRAME_PATCHES}$",
    ):
        decode_frame_request(body, 1, 1)


def test_decode_frame_request_enforces_full_snapshot_shape():
    valid = encode_frame(flags=FRAME_FULL_SNAPSHOT)
    assert decode_frame_request(valid, 2, 1).flags == FRAME_FULL_SNAPSHOT

    partial = encode_frame(
        flags=FRAME_FULL_SNAPSHOT,
        patch=(0, 0, 1, 1, bytes(range(4))),
    )
    with pytest.raises(RawImageError, match="exactly the whole framebuffer"):
        decode_frame_request(partial, 2, 1)


@pytest.mark.parametrize(
    "content_type",
    [FRAME_CONTENT_TYPE, FRAME_CONTENT_TYPE.upper(), f"{FRAME_CONTENT_TYPE}; v=1"],
)
def test_frame_content_type_accepts_declared_media_type(content_type):
    validate_frame_content_type(content_type)


def test_decode_rdp_frame_returns_zero_copy_compressed_patch():
    body = bytearray(
        encode_rdp_frame(
            patch=(0, 0, 2, 1, 24, True, b"\xf4\x02\x00abcdef")
        )
    )

    frame = decode_rdp_frame_request(body, 2, 1)

    assert frame.flags == 0
    assert len(frame.patches) == 1
    assert frame.patches[0].compressed
    assert frame.patches[0].bits_per_pixel == 24
    assert frame.patches[0].data_offset == struct.calcsize(
        "<4sHHHH"
    ) + struct.calcsize("<HHHHHHI")
    assert frame.body[frame.patches[0].data_offset] == 0xF4
    assert frame.patches[0].data.tolist() == list(b"\xf4\x02\x00abcdef")
    assert frame.chunks[0].own_y1 == 1
    frame.patches[0].data[0] = 42
    assert 42 in body


@pytest.mark.parametrize(
    ("bpp", "pixels"),
    [
        (16, bytes(range(4))),
        (24, bytes(range(6))),
        (32, bytes(range(8))),
    ],
)
def test_decode_rdp_frame_accepts_exact_uncompressed_depths(bpp, pixels):
    body = encode_rdp_frame(
        patch=(0, 0, 2, 1, bpp, False, pixels)
    )

    frame = decode_rdp_frame_request(body, 2, 1)

    assert frame.patches[0].bits_per_pixel == bpp
    assert not frame.patches[0].compressed


@pytest.mark.parametrize(
    ("body", "message"),
    [
        (b"", "shorter than its header"),
        (
            encode_rdp_frame(flags=1),
            "invalid RDP frame flags",
        ),
        (
            encode_rdp_frame(
                patch=(0, 0, 2, 1, 32, True, b"compressed")
            ),
            "compressed 32-bpp RDP patches are unsupported",
        ),
        (
            encode_rdp_frame(
                patch=(0, 0, 2, 1, 8, False, bytes((0, 1)))
            ),
            "unsupported RDP patch depth",
        ),
        (
            encode_rdp_frame(
                patch=(0, 0, 2, 1, 24, False, bytes(range(5)))
            ),
            "invalid uncompressed RDP patch length",
        ),
        (
            encode_rdp_frame(
                patch=(1, 0, 2, 1, 24, False, bytes(range(6)))
            ),
            "outside the framebuffer",
        ),
        (
            encode_rdp_frame(chunk=(0, 1, 1, 1)),
            "invalid RDP OCR chunk geometry",
        ),
        (encode_rdp_frame() + b"x", "trailing bytes"),
    ],
)
def test_decode_rdp_frame_rejects_invalid_wire_data(body, message):
    with pytest.raises(RawImageError, match=message):
        decode_rdp_frame_request(body, 2, 1)


def test_decode_rdp_frame_rejects_excess_patch_work():
    body = struct.pack(
        "<4sHHHH",
        RDP_FRAME_MAGIC,
        RDP_FRAME_VERSION,
        0,
        MAX_RDP_FRAME_PATCHES + 1,
        0,
    )

    with pytest.raises(
        RawImageError,
        match=rf"^RDP frame patch count exceeds {MAX_RDP_FRAME_PATCHES}$",
    ):
        decode_rdp_frame_request(body, 1, 1)

def test_decode_rdp_frame_rejects_compressed_decode_bomb():
    patch = (
        struct.pack(
            "<HHHHHHI",
            0,
            0,
            MAX_DIM,
            MAX_DIM,
            16,
            RDP_PATCH_COMPRESSED,
            1,
        )
        + b"\0"
    )
    body = (
        struct.pack(
            "<4sHHHH",
            RDP_FRAME_MAGIC,
            RDP_FRAME_VERSION,
            0,
            3,
            0,
        )
        + patch * 3
    )
    assert len(body) < 128

    with pytest.raises(
        RawImageError,
        match=rf"^RDP frame decoded pixel budget exceeds {MAX_RDP_DECODED_PIXELS}$",
    ):
        decode_rdp_frame_request(body, MAX_DIM, MAX_DIM)


@pytest.mark.parametrize(
    "content_type",
    [
        RDP_FRAME_CONTENT_TYPE,
        RDP_FRAME_CONTENT_TYPE.upper(),
        f"{RDP_FRAME_CONTENT_TYPE}; v=2",
    ],
)
def test_rdp_frame_content_type_accepts_declared_media_type(content_type):
    validate_rdp_frame_content_type(content_type)


def test_bounded_body_rejects_declared_and_streamed_overflow():
    declared = FakeRequest({"content-length": "9"}, [])
    with pytest.raises(RawImageError, match="exceeds 8 bytes"):
        asyncio.run(read_bounded_request_body(declared, limit=8))
    assert not declared.streamed

    streamed = FakeRequest({}, [b"1234", b"56789"])
    with pytest.raises(RawImageError, match="exceeds 8 bytes"):
        asyncio.run(read_bounded_request_body(streamed, limit=8))


class HeldUpload:
    """One resident-frame upload that holds its body until `finish` is set."""

    def __init__(self, budget, headers, limit):
        self.headers = headers
        self.reading = False
        self.finish = asyncio.Event()
        self.task = asyncio.create_task(self._run(budget, limit))

    async def stream(self):
        self.reading = True
        yield bytes(int(self.headers.get("content-length", "1")))

    async def _run(self, budget, limit):
        async with budget.reserve(upload_reservation_bytes(self, limit)):
            await read_bounded_request_body(self, limit)
            await self.finish.wait()


async def settle():
    for _ in range(10):
        await asyncio.sleep(0)


def test_upload_budget_bounds_bodies_held_at_once():
    async def run():
        budget = UploadBudget(300, max_request=200)
        uploads = [
            HeldUpload(budget, {"content-length": "150"}, 200) for _ in range(4)
        ]
        await settle()
        assert [u.reading for u in uploads] == [True, True, False, False]
        assert budget.used == 300

        uploads[0].finish.set()
        await settle()
        assert [u.reading for u in uploads] == [True, True, True, False]

        for upload in uploads:
            upload.finish.set()
        await asyncio.gather(*(u.task for u in uploads))
        assert all(u.reading for u in uploads)
        assert budget.used == 0

    asyncio.run(run())


def test_upload_budget_serves_waiters_in_arrival_order():
    async def run():
        budget = UploadBudget(300, max_request=300)
        first = HeldUpload(budget, {"content-length": "200"}, 300)
        await settle()
        # No content-length: the reservation is the whole 300-byte limit.
        chunked = HeldUpload(budget, {}, 300)
        await settle()
        small = HeldUpload(budget, {"content-length": "50"}, 300)
        await settle()
        assert (first.reading, chunked.reading, small.reading) == (True, False, False)

        first.finish.set()
        await settle()
        assert (chunked.reading, small.reading) == (True, False)

        chunked.finish.set()
        small.finish.set()
        await asyncio.gather(first.task, chunked.task, small.task)
        assert small.reading
        assert budget.used == 0

    asyncio.run(run())


def test_upload_budget_cancelled_waiter_frees_its_place():
    async def run():
        budget = UploadBudget(300, max_request=200)
        holder = HeldUpload(budget, {"content-length": "200"}, 200)
        await settle()
        cancelled = HeldUpload(budget, {"content-length": "200"}, 200)
        await settle()
        small = HeldUpload(budget, {"content-length": "100"}, 200)
        await settle()
        assert not small.reading

        cancelled.task.cancel()
        await settle()
        assert small.reading
        assert budget.used == 300

        holder.finish.set()
        small.finish.set()
        await asyncio.gather(holder.task, small.task)
        with pytest.raises(asyncio.CancelledError):
            await cancelled.task
        assert not cancelled.reading
        assert budget.used == 0

    asyncio.run(run())


def test_upload_budget_refuses_a_capacity_below_one_request():
    with pytest.raises(ValueError, match="below one 200-byte request"):
        UploadBudget(199, max_request=200)
