# A golden of part of a run of the shop demo: the calls from placing an order
# down to its charge, and nothing beside them. From the repository root:
#
#   praytel -e demo/checks/charge.star -- sh -c 'cd demo/workloads/shop && go run .'
#   git diff --exit-code demo/checks/charge.golden
#
# See docs/reference/praytel.1.md, "Queries".

call_chain = between(span(name = "Orders.Place"), span(name = "Gateway.Bank.Authorize"))

output(where(call_chain) | no_attrs() | snapshot("tree") | final | file("demo/checks/charge.golden"))
