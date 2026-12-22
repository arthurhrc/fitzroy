ALTER TABLE pedidos ADD COLUMN valor_centavos bigint;
UPDATE pedidos SET valor_centavos = valor * 100;
ALTER TABLE pedidos DROP COLUMN valor;
