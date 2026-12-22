# The calls from placing an order down to the bank, and nothing beside them.
place = span(name = "Orders.Place")
bank = span(name = "Gateway.Bank.Authorize")

output(where(between(place, bank)) | no_attrs() | snapshot("tree") | final | file("charge.golden"))
