-- A mesma conta certa, mas a trava do primeiro ALTER só sai no COMMIT: ninguém
-- lê pedidos enquanto o UPDATE percorre a tabela.
BEGIN;
ALTER TABLE pedidos ADD COLUMN valor_centavos bigint;
UPDATE pedidos SET valor_centavos = valor * 100;
ALTER TABLE pedidos DROP COLUMN valor;
COMMIT;
