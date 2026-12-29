import json
import os
import unittest
from unittest.mock import patch

if __package__:
    from . import outline
else:
    import outline


A = "00000000-0000-0000-0000-000000000001"
B = "00000000-0000-0000-0000-000000000002"


def metadata(identifier):
    return json.dumps({"document": {"id": identifier, "revision": 23, "title": "Test"}})


class OutlineTests(unittest.TestCase):
    @patch.object(outline, "_Client")
    def test_ids_first_deduplicate_bound_and_skip_empty_results(self, constructor):
        call = constructor.return_value.call
        call.side_effect = [
            [metadata(A), "first"],
            ["[]"],
            [metadata(A), metadata(B)],
            [metadata(B), "second", "part"],
        ]
        docs = list(outline.iter_documents(["missing", "match", "unused"], [A, A], 2))
        self.assertEqual([d["id"] for d in docs], [A, B])
        self.assertEqual(
            docs[1],
            {"id": B, "title": "Test", "revision": "23", "text": "second\npart"},
        )
        self.assertEqual(call.call_count, 4)
        self.assertEqual(
            call.call_args_list[0].kwargs, {"resource": "document", "id": A}
        )
        self.assertEqual(call.call_args_list[2].kwargs, {"query": "match", "limit": 2})

    @patch.object(outline, "_Client")
    def test_invalid_limit_or_no_input_never_connects(self, constructor):
        self.assertEqual(list(outline.iter_documents([], [], 0)), [])
        for limit in (0, 101):
            with self.assertRaises(ValueError):
                list(outline.iter_documents(["test"], [], limit))
        constructor.assert_not_called()

    @patch.object(outline, "_Client")
    def test_wrong_document_rejected(self, constructor):
        constructor.return_value.call.return_value = [metadata(B), "body"]
        with self.assertRaisesRegex(RuntimeError, "identity"):
            list(outline.iter_documents([], [A], 1))

    @patch.object(outline, "_Client")
    def test_malformed_response_is_not_logged(self, constructor):
        constructor.return_value.call.return_value = ["PRIVATE STRING"]
        with self.assertRaises(RuntimeError) as ctx:
            list(outline.iter_documents([], [A], 1))
        self.assertNotIn("PRIVATE STRING", str(ctx.exception))

    @patch.dict(os.environ, {"OUTLINE_API_TOKEN": "test"})
    @patch.object(outline.http.client, "HTTPSConnection")
    def test_json_and_sse(self, connection):
        response = connection.return_value.getresponse.return_value
        response.status = 200
        response.getheader.side_effect = lambda name, default=None: (
            "text/event-stream"
            if name == "Content-Type" and response.read.call_count == 2
            else default
        )
        result = {
            "id": 2,
            "result": {
                "content": [
                    {"type": "text", "text": metadata(B)},
                    {"type": "text", "text": "test"},
                ]
            },
        }
        response.read.side_effect = [
            b'{"id":1,"result":{"protocolVersion":"2025-06-18"}}',
            b"event: message\ndata: " + json.dumps(result).encode() + b"\n\n",
        ]
        self.assertEqual(next(outline.iter_documents([], [B], 1))["id"], B)
        connection.assert_called_with("outline.lucene.cc", timeout=20)
        self.assertEqual(connection.return_value.close.call_count, 3)

    @patch.dict(os.environ, {"OUTLINE_API_TOKEN": "test"})
    @patch.object(outline.http.client, "HTTPSConnection")
    def test_redirect_rejected(self, connection):
        connection.return_value.getresponse.return_value.status = 302
        with self.assertRaisesRegex(RuntimeError, "HTTP 302"):
            list(outline.iter_documents([], [A], 1))
        connection.assert_called_once()


if __name__ == "__main__":
    unittest.main()
